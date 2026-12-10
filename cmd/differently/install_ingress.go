package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

// Ingress and certificates are the same on every cluster Differently
// manages, so an application's chart needs no values that differ by cloud:
// one ingress controller (Traefik), one certificate tool (cert-manager), and
// two fixed names a chart is given, the IngressClass and the ClusterIssuer.
// What does differ by cloud, the annotations on the controller's own
// load balancer Service, is decided here and nowhere else.
//
// The charts are the projects' own, pinned by version and fetched by helm
// from the projects' chart repositories.
var clusterIngressRelease = struct {
	Traefik, TraefikRepo, CertManager, CertManagerChart string
}{
	Traefik:          "43.0.0", // Traefik v3.8.0
	TraefikRepo:      "https://traefik.github.io/charts",
	CertManager:      "v1.21.3",
	CertManagerChart: "oci://quay.io/jetstack/charts/cert-manager",
}

const (
	// clusterIngressClass is the IngressClass an application's Ingress names.
	clusterIngressClass = "differently"
	// clusterIssuer is the cert-manager ClusterIssuer an Ingress asks for a
	// certificate with the annotation cert-manager.io/cluster-issuer.
	clusterIssuer            = "differently"
	clusterIngressNamespace  = "differently-ingress"
	clusterIngressService    = "traefik"
	clusterCertNamespace     = "cert-manager"
	clusterIngressHTTPPort   = 30080
	clusterIngressHTTPSPort  = 30443
	letsEncryptDirectory     = "https://acme-v02.api.letsencrypt.org/directory"
	certificatesLetsEncrypt  = "letsencrypt"
	certificatesSelfSigned   = "self-signed"
	clusterIssuerAccountName = "differently-issuer-account"
)

// infraIngress is runtime.ingress: its presence installs the ingress
// controller and cert-manager on each cluster.
type infraIngress struct {
	// Certificates is letsencrypt (the default: certificates browsers trust,
	// issued once DNS points at the load balancer) or self-signed.
	Certificates string `json:"certificates,omitempty"`
	// Email is where Let's Encrypt sends expiry notices; optional.
	Email string `json:"email,omitempty"`
}

func (i *infraIngress) normalize() error {
	if i == nil {
		return nil
	}
	if i.Certificates == "" {
		i.Certificates = certificatesLetsEncrypt
	}
	if i.Certificates != certificatesLetsEncrypt && i.Certificates != certificatesSelfSigned {
		return errors.New("runtime.ingress.certificates must be letsencrypt or self-signed")
	}
	if i.Email != "" {
		if i.Certificates != certificatesLetsEncrypt {
			return errors.New("runtime.ingress.email is for letsencrypt certificates")
		}
		if a, err := mail.ParseAddress(i.Email); err != nil || a.Address != i.Email || strings.ContainsAny(i.Email, " \t\r\n") {
			return errors.New("runtime.ingress.email must be one email address")
		}
	}
	return nil
}

// ingressServiceAnnotations is the one place a cloud changes the ingress:
// the annotations its load balancer needs on the controller's Service.
func ingressServiceAnnotations(cloud string) map[string]string {
	switch cloud {
	case "aws":
		// A Network Load Balancer facing the internet, instead of the
		// Classic one a bare Service gets.
		return map[string]string{
			"service.beta.kubernetes.io/aws-load-balancer-type":   "nlb",
			"service.beta.kubernetes.io/aws-load-balancer-scheme": "internet-facing",
		}
	case "azure":
		// Traefik answers 404 on / with no route, which the Azure load
		// balancer's HTTP probe reads as down; probe the port instead.
		return map[string]string{"service.beta.kubernetes.io/port_80_health-probe_protocol": "Tcp",
			"service.beta.kubernetes.io/port_443_health-probe_protocol": "Tcp"}
	}
	return map[string]string{}
}

// ingressControllerValues are the Traefik chart's values. nodePorts is for a
// cluster with no cloud load balancer (kind, minikube): the controller then
// listens on every node's ports 30080 and 30443.
func ingressControllerValues(cloud string, nodePorts bool) map[string]any {
	service := map[string]any{"annotations": ingressServiceAnnotations(cloud), "spec": map[string]any{"type": "LoadBalancer"}}
	ports := map[string]any{}
	if nodePorts {
		service = map[string]any{"spec": map[string]any{"type": "NodePort"}}
		ports = map[string]any{"web": map[string]any{"nodePort": clusterIngressHTTPPort}, "websecure": map[string]any{"nodePort": clusterIngressHTTPSPort}}
	}
	return map[string]any{
		// Not the cluster's default class: only an Ingress that names it is
		// served, so a controller already in the cluster keeps its own.
		"ingressClass": map[string]any{"enabled": true, "isDefaultClass": false, "name": clusterIngressClass},
		"providers": map[string]any{
			"kubernetesIngress": map[string]any{"enabled": true, "ingressClass": clusterIngressClass,
				"publishedService": map[string]any{"enabled": !nodePorts}},
			"kubernetesCRD": map[string]any{"enabled": false},
		},
		"service": service,
		"ports":   ports,
	}
}

// clusterIssuerManifest is the ClusterIssuer named clusterIssuer.
func clusterIssuerManifest(in infraIngress) []byte {
	spec := map[string]any{"selfSigned": map[string]any{}}
	if in.Certificates != certificatesSelfSigned {
		acme := map[string]any{
			"server":              letsEncryptDirectory,
			"privateKeySecretRef": map[string]string{"name": clusterIssuerAccountName},
			// The HTTP challenge is answered through the same ingress, so it
			// works the same on every cloud and needs no DNS credentials.
			"solvers": []any{map[string]any{"http01": map[string]any{"ingress": map[string]string{"ingressClassName": clusterIngressClass}}}},
		}
		if in.Email != "" {
			acme["email"] = in.Email
		}
		spec = map[string]any{"acme": acme}
	}
	raw, _ := json.Marshal(map[string]any{"apiVersion": "cert-manager.io/v1", "kind": "ClusterIssuer",
		"metadata": map[string]any{"name": clusterIssuer, "labels": map[string]string{"app.kubernetes.io/managed-by": "differently"}},
		"spec":     spec})
	return raw
}

// ingressSteps is the whole sequence for one Kubernetes context. values is
// the path of the Traefik values file.
func ingressSteps(kubeContext, values string, in infraIngress) []installStep {
	kubectl := func(args ...string) []string { return append([]string{"kubectl", "--context", kubeContext}, args...) }
	helm := func(release, namespace string, chart ...string) []string {
		args := append([]string{"helm", "upgrade", "--install", release}, chart...)
		return append(args, "--kube-context", kubeContext, "--namespace", namespace, "--create-namespace", "--wait", "--timeout", "8m")
	}
	kind := "Let's Encrypt"
	if in.Certificates == certificatesSelfSigned {
		kind = "self-signed"
	}
	return []installStep{
		{Args: append(helm("cert-manager", clusterCertNamespace, clusterIngressRelease.CertManagerChart, "--version", clusterIngressRelease.CertManager), "--set", "crds.enabled=true"),
			Label: "Installing cert-manager " + clusterIngressRelease.CertManager},
		{Args: append(helm(clusterIngressService, clusterIngressNamespace, "traefik", "--repo", clusterIngressRelease.TraefikRepo, "--version", clusterIngressRelease.Traefik), "--values", values),
			Label: "Installing the Traefik ingress controller (chart " + clusterIngressRelease.Traefik + ") with IngressClass " + clusterIngressClass},
		{Args: kubectl("apply", "-f", "-"), Input: clusterIssuerManifest(in), Label: "Creating ClusterIssuer " + clusterIssuer + " (" + kind + ")",
			Show: strings.Join(kubectl("apply", "-f", "-"), " ") + "   # ClusterIssuer " + clusterIssuer + ", " + kind + " certificates"},
	}
}

// ingressReview is what the person sees before running the step.
func ingressReview(kubeContext string, in infraIngress) [][]string {
	var review [][]string
	for _, step := range ingressSteps(kubeContext, "<values Differently writes for this cloud>", in) {
		if step.Show != "" {
			review = append(review, []string{step.Show})
			continue
		}
		review = append(review, step.Args)
	}
	return review
}

// installIngress installs the controller, cert-manager and the issuer on one
// context. Every step is safe to run again.
func installIngress(ctx context.Context, kubeContext, cloud string, nodePorts bool, in infraIngress, progress func(string)) error {
	dir, err := os.MkdirTemp("", "differently-ingress-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	raw, err := yaml.Marshal(ingressControllerValues(cloud, nodePorts))
	if err != nil {
		return err
	}
	values := filepath.Join(dir, "traefik-values.yaml")
	if err := os.WriteFile(values, raw, 0o600); err != nil {
		return err
	}
	for _, step := range ingressSteps(kubeContext, values, in) {
		tool, ok := installFixTools[step.Args[0]]
		if !ok {
			return fmt.Errorf("setup steps cannot run %s", step.Args[0])
		}
		progress(step.Label)
		if out, err := runInstallCommand(ctx, step.Input, tool, step.Args[1:]...); err != nil {
			return ingressStepError(step.Label, out, err)
		}
	}
	if !nodePorts {
		waitIngressAddress(ctx, kubeContext, progress)
	}
	return nil
}

// A cloud gives a new load balancer its address a minute or two after the
// controller's Service asks for one. Installing the ingress waits for it, at
// most ingressAddressWait, asking every ingressAddressPoll and saying so every
// ingressAddressSay, so apply ends with the address DNS or a trial address
// needs instead of "run diff again in a minute".
var (
	ingressAddressWait = 5 * time.Minute
	ingressAddressPoll = 5 * time.Second
	ingressAddressSay  = 30 * time.Second
)

// waitIngressAddress waits for the controller's load balancer to have an
// address and says which. Still having none when the wait ends is not a
// failure: the cloud is still making it, and diff reads it later.
func waitIngressAddress(ctx context.Context, kubeContext string, progress func(string)) {
	start := time.Now()
	said := start
	progress(fmt.Sprintf("Waiting for the load balancer's address (at most %s)", ingressAddressWait))
	var last error
	for {
		var s ingressState
		last = s.readService(ctx, kubeContext)
		switch {
		case last == nil && s.Address != "":
			progress("The load balancer's address is " + s.Address)
			return
		case last == nil && !s.loadBalancer:
			progress("Service " + clusterIngressNamespace + "/" + clusterIngressService + " is not a load balancer, so it gets no address of its own")
			return
		}
		waited := time.Since(start)
		if waited >= ingressAddressWait {
			break
		}
		if time.Since(said) >= ingressAddressSay {
			said = time.Now()
			progress(fmt.Sprintf("Still waiting for the load balancer's address (%s)", waited.Round(time.Second)))
		}
		select {
		case <-ctx.Done():
			last = ctx.Err()
		case <-time.After(min(ingressAddressPoll, ingressAddressWait-waited)):
			continue
		}
		break
	}
	if last != nil {
		progress("Could not read the load balancer's address: " + toolProblem(last) + ". Run diff again to see it")
		return
	}
	progress(fmt.Sprintf("The load balancer has no address after %s: the cloud is still making it. Run diff again in a few minutes to see it", ingressAddressWait))
}

// ingressStepError reports a failed step with the tool's last line. helm
// upgrade --install opens with a notice ("Release ... does not exist.
// Installing it now.") and ends with the reason, so the first line would
// hide why it failed.
func ingressStepError(label string, out []byte, err error) error {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
		return fmt.Errorf("%s: %s", label, last)
	}
	return fmt.Errorf("%s: %w", label, err)
}

// ingressState is what a cluster's ingress looks like now.
type ingressState struct {
	// Class and Issuer are the names an application's Ingress uses; empty
	// when the cluster has none by that name.
	Class  string `json:"class,omitempty"`
	Issuer string `json:"issuer,omitempty"`
	// Certificates is letsencrypt or self-signed, read from the issuer.
	Certificates string `json:"certificates,omitempty"`
	Email        string `json:"email,omitempty"`
	// Address is the load balancer's IP address or host name, once the
	// cloud has given it one: where DNS for every application points.
	Address string `json:"address,omitempty"`
	// NodePorts says the controller listens on every node's ports 30080 and
	// 30443 instead of a cloud load balancer (a local cluster).
	NodePorts bool `json:"nodePorts,omitempty"`
	// A LoadBalancer Service may exist before the cloud assigns an address.
	loadBalancer      bool
	multipleAddresses bool
	// Controller and CertManager are the charts of the two Helm releases,
	// such as traefik-43.0.0; empty when a release is missing or its last
	// install or upgrade did not finish.
	Controller  string `json:"controller,omitempty"`
	CertManager string `json:"certManager,omitempty"`
}

// matches says whether the cluster already has what the file asks for: the
// class and the issuer as the file describes them, and both releases
// deployed at the pinned chart versions. A release left failed by an
// interrupted install, or at another version after the pin moved, is a step
// again.
func (s ingressState) matches(in infraIngress, nodePorts bool) bool {
	return ((nodePorts && s.NodePorts) || (!nodePorts && s.loadBalancer)) &&
		s.Class != "" && s.Issuer != "" && s.Certificates == in.Certificates && s.Email == in.Email &&
		s.Controller == "traefik-"+clusterIngressRelease.Traefik && s.CertManager == "cert-manager-"+clusterIngressRelease.CertManager
}

// deployedChart is the chart of a Helm release whose last install or upgrade
// finished, or "" when there is none by that name.
func deployedChart(ctx context.Context, kubeContext, namespace, release string) (string, error) {
	raw, err := toolRun(ctx, "helm", "list", "--kube-context", kubeContext, "--namespace", namespace, "--deployed", "--output", "json")
	if err != nil {
		return "", err
	}
	var releases []struct{ Name, Status, Chart string }
	if err := json.Unmarshal([]byte(raw), &releases); err != nil {
		return "", errors.New("helm list returned an unreadable answer")
	}
	for _, r := range releases {
		if r.Name == release && r.Status == "deployed" {
			return r.Chart, nil
		}
	}
	return "", nil
}

// Read named objects through their stable API paths. Asking kubectl to
// discover an optional CRD on a new cluster can use up the tool deadline.
func ingressObject(ctx context.Context, kube, resource, path string, out any) (bool, error) {
	raw, err := toolRun(ctx, "kubectl", "--context", kube, "get", "--raw", path)
	if err != nil {
		if strings.Contains(err.Error(), "(NotFound)") {
			return false, nil
		}
		return false, fmt.Errorf("%s: %w", resource, err)
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		return false, fmt.Errorf("%s: invalid Kubernetes response: %w", resource, err)
	}
	return true, nil
}

// clusterIssuerObject is what Differently reads of a cert-manager
// ClusterIssuer: whether it asks an ACME server or signs itself.
type clusterIssuerObject struct {
	Metadata struct{ Name string }
	Spec     struct {
		ACME       *struct{ Server, Email string }
		SelfSigned *struct{}
	}
}

func readIngress(ctx context.Context, kubeContext string) (ingressState, error) {
	var s ingressState
	var class struct{ Metadata struct{ Name string } }
	_, err := ingressObject(ctx, kubeContext, "IngressClass "+clusterIngressClass, "/apis/networking.k8s.io/v1/ingressclasses/"+clusterIngressClass, &class)
	if err != nil {
		return s, err
	}
	s.Class = class.Metadata.Name
	var issuer clusterIssuerObject
	found, err := ingressObject(ctx, kubeContext, "ClusterIssuer "+clusterIssuer, "/apis/cert-manager.io/v1/clusterissuers/"+clusterIssuer, &issuer)
	if err != nil {
		return s, err
	}
	if found {
		s.Issuer = issuer.Metadata.Name
		if issuer.Spec.ACME != nil {
			s.Certificates = certificatesLetsEncrypt
			s.Email = issuer.Spec.ACME.Email
		}
		if issuer.Spec.SelfSigned != nil {
			s.Certificates = certificatesSelfSigned
		}
	}
	if s.Class == "" && s.Issuer == "" {
		return s, nil
	}
	if s.Controller, err = deployedChart(ctx, kubeContext, clusterIngressNamespace, clusterIngressService); err != nil {
		return s, fmt.Errorf("Helm release %s/%s: %w", clusterIngressNamespace, clusterIngressService, err)
	}
	if s.CertManager, err = deployedChart(ctx, kubeContext, clusterCertNamespace, "cert-manager"); err != nil {
		return s, fmt.Errorf("Helm release %s/cert-manager: %w", clusterCertNamespace, err)
	}
	if s.Class != "" {
		err = s.readService(ctx, kubeContext)
	}
	return s, err
}

// DNS only needs permission to read the controller Service.
func (s *ingressState) readService(ctx context.Context, kubeContext string) error {
	service, err := toolRun(ctx, "kubectl", "--context", kubeContext, "-n", clusterIngressNamespace, "get", "service", clusterIngressService, "--ignore-not-found", "-o",
		`jsonpath={.spec.type}{"|"}{range .status.loadBalancer.ingress[*]}{.ip}{" "}{.hostname}{" "}{end}{"|"}`+
			`{.spec.ports[?(@.name=="web")].nodePort}{"|"}{.spec.ports[?(@.name=="websecure")].nodePort}`)
	if err != nil {
		return fmt.Errorf("Service %s/%s: %w", clusterIngressNamespace, clusterIngressService, err)
	}
	kind, details, _ := strings.Cut(service, "|")
	addresses, ports, _ := strings.Cut(details, "|")
	if addrs := strings.Fields(addresses); len(addrs) > 0 {
		// A dual-stack load balancer lists an IPv6 address too, in any
		// order: an IPv4 address is the one every network reaches.
		s.Address = addrs[0]
		if i := slices.IndexFunc(addrs, func(a string) bool { ip, err := netip.ParseAddr(a); return err == nil && ip.Is4() }); i >= 0 {
			s.Address = addrs[i]
		}
		s.multipleAddresses = len(addrs) > 1
	}
	s.loadBalancer = kind == "LoadBalancer"
	s.NodePorts = kind == "NodePort" && ports == fmt.Sprintf("%d|%d", clusterIngressHTTPPort, clusterIngressHTTPSPort)
	return nil
}

// ingressDNS reports the DNS record that points at a ready load balancer.
func ingressDNS(s ingressState) string {
	names := "IngressClass " + clusterIngressClass + ", ClusterIssuer " + clusterIssuer + " (" + s.Certificates + ")"
	switch {
	case s.NodePorts:
		return fmt.Sprintf("Ingress: %s, on every node's ports %d (HTTP) and %d (HTTPS).", names, clusterIngressHTTPPort, clusterIngressHTTPSPort)
	case s.Address == "":
		return "Ingress: " + names + ". The load balancer has no address yet; run diff again in a minute."
	}
	record := "a CNAME"
	if ip, err := netip.ParseAddr(s.Address); err == nil {
		record = "an A"
		if ip.Is6() {
			record = "an AAAA"
		}
	}
	return "Ingress: " + names + ". Point each application's host name at " + s.Address + " with " + record + " record. Review a setup file DNS entry with differently cloud dns diff NAME. For a trial with no DNS of your own, give a stack inputs.address: trial."
}

func infraIngressAction(kubeContext string, in infraIngress) infraAction {
	return infraAction{
		Description: "Install ingress on " + kubeContext + ": Traefik " + clusterIngressRelease.Traefik + " as IngressClass " + clusterIngressClass +
			", cert-manager " + clusterIngressRelease.CertManager + " and ClusterIssuer " + clusterIssuer + " (" + in.Certificates + ")",
		Commands: ingressReview(kubeContext, in),
		Ingress:  kubeContext,
	}
}

// ingressCmd installs the same ingress on a cluster Differently did not
// create, named by its kubectl context.
func ingressCmd() *cobra.Command {
	var kubeContext string
	var in infraIngress
	var cloud string
	var nodePorts, yes bool
	cmd := &cobra.Command{Use: "ingress", Short: "Show or install the ingress controller and certificate issuer on one kubectl context", Args: cobra.NoArgs,
		Long: `Differently gives every cluster it creates the same ingress, so an
application's chart needs no values that differ by cloud: the Traefik ingress
controller as IngressClass "differently", cert-manager, and a ClusterIssuer
named "differently". differently cloud apply installs them when the setup
file has runtime.ingress.

This command does the same on a cluster named by its kubectl context: one
you created yourself, or a local one. Without --yes it reports what the
cluster has and prints the steps. Pass --cloud for a cluster on Google Cloud,
Azure or AWS, so the controller's load balancer gets the annotations that
cloud needs (on AWS, an internet-facing Network Load Balancer). With --node-ports the controller listens
on every node's ports 30080 and 30443 instead of asking the cloud for a load
balancer, which a local cluster (kind, minikube) cannot give.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if kubeContext == "" || strings.HasPrefix(kubeContext, "-") {
				return errors.New("name the cluster with --context, as kubectl config get-contexts lists it")
			}
			if cloud != "" && infraKinds[cloud].Kind == "" {
				return errors.New("--cloud must be gcp, azure or aws")
			}
			if cloud != "" && nodePorts {
				return errors.New("--node-ports asks for no load balancer, so --cloud has nothing to set")
			}
			if err := in.normalize(); err != nil {
				return errors.New(strings.NewReplacer("runtime.ingress.certificates", "--certificates", "runtime.ingress.email", "--email").Replace(err.Error()))
			}
			out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
			state, err := readIngress(cmd.Context(), kubeContext)
			if refused := asSignIn(kubeAccess(cmd.Context(), err, kubeUse{Writes: true})); refused != nil {
				// Cut to one cell, the refusal would lose who may not do what.
				// The ingress is every stack's way in: no binding is offered.
				refused.Who, refused.Commands = "", nil
				refused.Then = fmt.Sprintf("The ingress controller, IngressClass differently and ClusterIssuer differently belong to the whole cluster, so a cluster admin installs them: run differently cloud ingress again with --context naming a cluster admin's kubectl context instead of %s.", kubeContext)
				return fmt.Errorf("could not read %s: %w", kubeContext, refused)
			}
			if err != nil {
				return fmt.Errorf("could not read %s: %s", kubeContext, toolProblem(err))
			}
			if state.matches(in, nodePorts) {
				if flagOutput == "json" {
					return cloudJSON(out, state)
				}
				fmt.Fprintln(out, ingressDNS(state))
				return nil
			}
			action := infraIngressAction(kubeContext, in)
			if flagOutput != "json" || !yes {
				fmt.Fprintf(out, "+ %s\n", action.Description)
				for _, c := range action.Commands {
					fmt.Fprintf(out, "    %s\n", strings.Join(c, " "))
				}
			}
			if !yes {
				// Exit 3: nothing was installed, which a script must not take
				// for done.
				return notApplied(errors.New("nothing was installed: review the steps above, then run again with --yes"))
			}
			run, cancel := context.WithTimeout(cmd.Context(), 20*time.Minute)
			defer cancel()
			if err := installIngress(run, kubeContext, cloud, nodePorts, in, func(step string) { fmt.Fprintln(errOut, step) }); err != nil {
				return err
			}
			if state, err = readIngress(cmd.Context(), kubeContext); err != nil {
				return fmt.Errorf("installed, but could not read %s: %s", kubeContext, toolProblem(err))
			}
			if flagOutput == "json" {
				return cloudJSON(out, state)
			}
			fmt.Fprintln(out, ingressDNS(state))
			return nil
		}}
	cmd.Flags().StringVar(&kubeContext, "context", "", "the kubectl context of the cluster")
	cmd.Flags().StringVar(&in.Certificates, "certificates", "", "letsencrypt (default) or self-signed")
	cmd.Flags().StringVar(&in.Email, "email", "", "where Let's Encrypt sends expiry notices (optional)")
	cmd.Flags().StringVar(&cloud, "cloud", "", "the cloud the cluster runs on (gcp, azure or aws), so its load balancer gets that cloud's annotations")
	cmd.Flags().BoolVar(&nodePorts, "node-ports", false, "listen on node ports 30080 and 30443 instead of a cloud load balancer (local clusters)")
	cmd.Flags().BoolVar(&yes, "yes", false, "run the listed steps")
	return cmd
}
