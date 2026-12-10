package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/registry"
)

// Every image a stack runs is resolved to a digest when the stack is read
// (docs/stacks/deploy.md, "Images by digest"): its containers, its init
// containers and its jobs, as the chart renders them with the stack's own
// values. A container service deploys the digest and never the tag; a
// cluster still pulls by tag, and diff says which digest the tag gives
// today. An image that is missing, a registry that cannot be reached, or
// a tag that moved between the plan and the change stops apply before
// anything changes, naming the image.

// stackImage is one image of a stack's rendered chart, resolved.
type stackImage struct {
	// Image is the reference the chart renders.
	Image string `json:"image"`
	// Digest is what is deployed: the image's own digest when the chart
	// fixes it by one, else the manifest the tag points at for Platform.
	Digest string `json:"digest"`
	// Platform is what the digest was checked for: linux/amd64 or
	// linux/arm64 on a container service, "" on a cluster, whose nodes
	// each pull the image for their own.
	Platform string `json:"platform,omitempty"`
	// Pinned says the chart fixes the image by digest.
	Pinned bool `json:"pinned,omitempty"`
	// Ref is the reference to deploy: the name, then @sha256:….
	Ref string `json:"ref"`
	// Where are the workloads and containers that run it.
	Where []string `json:"where"`
}

// readStackImages is resolveStackImages, which practice mode, rendering
// no chart, replaces.
var readStackImages = resolveStackImages

// imageResolver reads images from their registries.
type imageResolver interface {
	Resolve(ctx context.Context, image string, want *registry.Platform) (registry.Resolved, error)
}

// newImageResolver makes the resolver for one stack, which signs in with
// creds. The tests replace it, so no test reaches a real registry.
var newImageResolver = func(creds registry.Credentials) imageResolver {
	return &registry.Resolver{Credentials: creds}
}

// stackCredentials gives the stack's registry sign-in, the one its image
// pull Secret holds, to that registry alone. The references are read only
// when the registry asks for a sign-in.
func stackCredentials(s chart.Stack) registry.Credentials {
	return func(domain string) (string, string, error) {
		if s.Registry == nil || !registry.SameRegistry(domain, s.RegistryHost()) {
			return "", "", nil
		}
		_, user, password, err := registrySignIn(s)
		return user, password, err
	}
}

// imagePlatform is the platform the stack's images must be built for:
// nil on a cluster, else linux and the architecture where it runs names.
func (w *stackWork) imagePlatform() *registry.Platform {
	if w.onCluster() {
		return nil
	}
	arch := w.at.Arch
	if arch == "" {
		arch = "amd64"
	}
	return &registry.Platform{OS: "linux", Architecture: arch}
}

// resolveStackImages renders the chart with the stack's values, keeps its
// portable form on w.form, and resolves every image it runs. Every image
// that cannot be resolved is named, each on a line.
func resolveStackImages(ctx context.Context, w *stackWork) error {
	form, err := w.renderForm(ctx)
	if err != nil {
		return err
	}
	images := map[string]*stackImage{}
	for _, o := range form.Objects {
		if o.Workload == nil {
			continue
		}
		for _, list := range []struct {
			what       string
			containers []chart.PortableContainer
		}{{"container", o.Workload.Containers}, {"init container", o.Workload.Init}} {
			for _, c := range list.containers {
				im := images[c.Image]
				if im == nil {
					im = &stackImage{Image: c.Image}
					images[c.Image] = im
				}
				im.Where = append(im.Where, fmt.Sprintf("%s, %s %s", o, list.what, c.Name))
			}
		}
	}
	r := newImageResolver(stackCredentials(w.stack))
	want := w.imagePlatform()
	var problems []string
	var signIn *signInError
	for _, ref := range sortedKeysOf(images) {
		im := images[ref]
		got, err := r.Resolve(ctx, ref, want)
		if err != nil {
			problems = append(problems, fmt.Sprintf("image %s (%s): %s", ref, im.Where[0], imageProblem(ref, err)))
			var refused *registry.Refused
			if parsed, perr := registry.Parse(ref); signIn == nil && perr == nil && errors.As(err, &refused) {
				// One fix for every image the same refusal stops.
				signedIn := refused.SignedIn && registry.SameRegistry(parsed.Domain, w.stack.RegistryHost())
				signIn = registryRefusal(w.name, w.stack, parsed.Domain, parsed.Repository, "the image "+ref, refused.Status, signedIn)
			}
			continue
		}
		parsed, err := registry.Parse(ref)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		im.Digest, im.Platform, im.Pinned, im.Ref = got.Digest, got.Platform, got.Pinned, parsed.Pinned(got.Digest)
	}
	if len(problems) > 0 {
		lines := strings.Join(append([]string{"images: nothing is deployed until every image of the chart can be pulled:"}, problems...), "\n")
		if signIn != nil {
			// The lines stay as they are, and the sign-in that fixes them follows.
			return &signInError{Problem: lines, Commands: signIn.Commands, Then: signIn.Then, Note: signIn.Note}
		}
		return errors.New(lines)
	}
	for i := range form.Objects {
		wl := form.Objects[i].Workload
		if wl == nil {
			continue
		}
		for _, list := range [][]chart.PortableContainer{wl.Containers, wl.Init} {
			for j := range list {
				list[j].Digest = images[list[j].Image].Digest
			}
		}
	}
	w.form, w.images = form, images
	return nil
}

// renderForm renders the chart with the values apply gives Helm, with a
// stand-in for each need's connection, which is read only at apply, and
// the stack's values files merged last. It renders as the contract check
// does, as the release "check".
func (w *stackWork) renderForm(ctx context.Context) (*chart.Portable, error) {
	values, err := w.dep.HelmValues(standInConnections(w.dep))
	if err != nil {
		return nil, err
	}
	for _, f := range w.files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var more map[string]any
		if err := yaml.Unmarshal(b, &more); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		mergeValues(values, more)
	}
	out, err := chartRender(ctx, w.chartDir, values)
	if err != nil {
		return nil, fmt.Errorf("helm could not render the chart %s %s with the stack's values, to read its images: %s", w.chartName, w.chartVersion, firstLine(err.Error()))
	}
	return chart.PortableOf(out, "check")
}

// standInConnections are connections for every need a chart value reads,
// made up and never a secret: what renderForm renders with before the
// needs exist.
func standInConnections(dep *chart.Deployment) map[string]chart.Connection {
	kind := map[string]string{}
	for _, n := range dep.Needs {
		kind[n.Name] = n.Type
	}
	out := map[string]chart.Connection{}
	for _, v := range dep.Values {
		if v.Need == "" {
			continue
		}
		host := strings.ToLower(v.Need) + ".differently.invalid"
		port := map[string]int{"mysql": 3306, "postgres": 5432, "redis": 6379}[kind[v.Need]]
		if port == 0 {
			port = 443
		}
		word := "differently-" + strings.ToLower(v.Need)
		out[v.Need] = chart.Connection{URL: "https://" + host, Host: host, Port: port, Database: word, Username: word, TLS: true,
			Key: word, Organization: word, Project: word, Template: word,
			Endpoint: "https://" + host, Bucket: word, Region: "differently-region", PathStyle: true}
	}
	return out
}

// pinnedImage is the reference a platform deploys for an image of the
// rendered chart: name@sha256:…, never the tag. An image that was not
// resolved when the stack was read is refused, so nothing falls back to
// a tag.
func (w *stackWork) pinnedImage(image string) (string, error) {
	im := w.images[image]
	if im == nil || im.Digest == "" {
		return "", fmt.Errorf("image %s was not resolved to a digest when the stack was read, so it is not deployed: run differently diff again", image)
	}
	return im.Ref, nil
}

// imageList is the stack's images in order, for the plan.
func (w *stackWork) imageList() []stackImage {
	out := make([]stackImage, 0, len(w.images))
	for _, ref := range sortedKeysOf(w.images) {
		out = append(out, *w.images[ref])
	}
	return out
}

// imageLines say which digest each image is deployed as, or on a cluster
// which digest its tag gives today.
func imageLines(images []stackImage, p platform.Name) []string {
	var lines []string
	for _, im := range images {
		switch {
		case im.Pinned:
			lines = append(lines, fmt.Sprintf("image %s: fixed by digest in the chart, and in the registry", im.Image))
		case p == platform.Cluster:
			lines = append(lines, fmt.Sprintf("image %s is %s today; the cluster pulls it by tag", im.Image, im.Digest))
		default:
			lines = append(lines, fmt.Sprintf("image %s is deployed as %s (%s)", im.Image, im.Digest, im.Platform))
		}
	}
	return lines
}

// checkImages resolves the stack's images again, right before anything
// is changed, and refuses when one is missing or no longer the digest the
// plan was made with.
func (w *stackWork) checkImages(ctx context.Context) error {
	if len(w.images) == 0 {
		return nil
	}
	r := newImageResolver(stackCredentials(w.stack))
	want := w.imagePlatform()
	var problems []string
	for _, ref := range sortedKeysOf(w.images) {
		im := w.images[ref]
		got, err := r.Resolve(ctx, ref, want)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("image %s: %s", ref, imageProblem(ref, err)))
		case got.Digest != im.Digest:
			problems = append(problems, fmt.Sprintf("image %s was %s when the plan was made and is %s now: its tag moved", ref, im.Digest, got.Digest))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("stack %s: %s. Nothing of it was changed: run differently diff to see the images as they are now", w.name, strings.Join(problems, "; "))
	}
	return nil
}

// imageProblem is a registry's error said after the image's name, without
// naming it twice.
func imageProblem(ref string, err error) string {
	msg := err.Error()
	if rest, ok := strings.CutPrefix(msg, ref+": "); ok {
		return rest
	}
	if rest, ok := strings.CutPrefix(msg, ref+" "); ok {
		return "it " + rest
	}
	return msg
}
