package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/healthjob"
	"github.com/different-ai/differently/internal/rights"
	"github.com/different-ai/differently/internal/tfrun"
	"github.com/different-ai/differently/internal/updates"
	"github.com/different-ai/differently/internal/version"
)

// A target whose stacks run on a container service has a health job
// (docs/stacks/platforms.md#health-rollback-and-status): every
// healthjob.EveryMinutes it calls each stack platform's Health, as diff and
// update do, and writes what it read beside each stack's state in the
// target's bucket. differently status and the local console's project page
// read it from there. For a stack with a version range it also reads the
// stack's signed update feed, checks it as differently update does, and
// says in the same record when an update is ready; it never updates a
// stack, and it reads its update record without writing it. It reports to
// nothing outside the account.
//
// A person's differently apply makes the job and its identity, with the
// rights this release declares (healthjob.Rights), and records them as
// approved in the target's bucket. The job checks the rights its own
// release needs against that approval before it reads anything; more
// needed stops it, and a person approves them by running differently apply,
// whose diff shows them.

// healthSetup is what the job is given, in healthjob.SetupVariable. It
// holds no secret: names, and the approved rights.
type healthSetup struct {
	Format       int           `json:"format"`
	Installation string        `json:"installation"`
	Target       healthTarget  `json:"target"`
	Stacks       []healthStack `json:"stacks"`
	// ECSCluster is where the target's stacks run on ECS; Region and
	// ProjectNumber where they run on Cloud Run.
	ECSCluster    string `json:"ecsCluster,omitempty"`
	Region        string `json:"region,omitempty"`
	ProjectNumber string `json:"projectNumber,omitempty"`
	// Approved are the rights the person's apply gave the job's identity.
	Approved rights.Set `json:"approved"`
}

const healthSetupFormat = 1

type healthTarget struct {
	Name          string `json:"name"`
	Cloud         string `json:"cloud"`
	Account       string `json:"account"`
	Location      string `json:"location"`
	ResourceGroup string `json:"resourceGroup,omitempty"`
	Tenant        string `json:"tenant,omitempty"`
}

type healthStack struct {
	Name      string        `json:"name"`
	Platform  platform.Name `json:"platform"`
	Namespace string        `json:"namespace"`
	// Updates is what the job reads to say an update is ready, from the
	// setup file: nil when the stack has no version range.
	Updates *healthUpdates `json:"updates,omitempty"`
}

// healthUpdates are a ranged stack's range, chart and feed, all public:
// the feed's address and the publisher's public keys. With no feed or
// keys here the job trusts those the stack's update record holds, as
// differently update does.
type healthUpdates struct {
	Range   string   `json:"range"`
	Release string   `json:"release"`
	Feed    string   `json:"feed,omitempty"`
	Keys    []string `json:"keys,omitempty"`
	Channel string   `json:"channel,omitempty"`
}

// healthApproval is what a person's apply leaves of the job in the
// target's bucket (healthjob.ApprovalKey): what diff compares, and the
// rights it approved.
type healthApproval struct {
	Release string   `json:"release"`
	Image   string   `json:"image"`
	Stacks  []string `json:"stacks"`
	// Config is the SHA-256 of the configuration that was applied.
	Config string `json:"config"`
	// Updates are the stacks whose signed feed the job reads.
	Updates  []string   `json:"updates,omitempty"`
	Approved rights.Set `json:"approved"`
	At       string     `json:"at"`
}

// healthRecord is one stack's health as the job read it
// (healthjob.RecordKey).
type healthRecord struct {
	Format       int             `json:"format"`
	Stack        string          `json:"stack"`
	Platform     platform.Name   `json:"platform"`
	Checked      string          `json:"checked"`
	Release      string          `json:"release"`
	EveryMinutes int             `json:"everyMinutes"`
	Services     []serviceHealth `json:"services"`
	// Problem is why Health could not be read; Refused why the job read
	// nothing at all.
	Problem string `json:"problem,omitempty"`
	Refused string `json:"refused,omitempty"`
	// Update is the newest version the stack's signed feed lets it take
	// now, and UpdateProblem why the feed could not be read. The job only
	// says so: a person or a runner of theirs takes it with differently
	// update.
	Update        *healthUpdate `json:"update,omitempty"`
	UpdateProblem string        `json:"updateProblem,omitempty"`
}

// healthUpdate is an update the job found ready.
type healthUpdate struct {
	Version   string `json:"version"`
	Installed string `json:"installed"`
	Feed      string `json:"feed"`
}

// words says an update that is ready, and that nothing takes it unless
// someone runs differently update: the one sentence the job, differently
// status and the console's Health tab say.
func (u healthUpdate) words() string {
	return fmt.Sprintf("Update ready: %s (%s runs), offered by its signed feed; differently update takes it, and nothing takes it on its own.", u.Version, u.Installed)
}

// updateProblemWords says why the job could not read a stack's update
// feed, in the job, differently status and the console alike. It never
// says the stack is up to date.
func updateProblemWords(problem string) string {
	return "The health job could not read the stack's update feed: " + strings.TrimSuffix(problem, ".") + "."
}

func onContainerService(n platform.Name) bool {
	return n != "" && n != platform.Cluster && platform.Service(n.Cloud()) == n
}

// stateObjects reads and writes objects in a target's state bucket with
// its cloud's CLI, as the person or the job signed in.
type stateObjects struct {
	installation string
	t            infraTarget
}

func (s stateObjects) config() tfrun.Config {
	return tfrun.Config{Installation: s.installation, Target: tfrun.Target{Name: s.t.Name, Cloud: s.t.Cloud, Account: s.t.Account,
		Location: s.t.Location, ResourceGroup: s.t.ResourceGroup, Tenant: s.t.Tenant, Identity: s.t.Identity, CLIProfile: s.t.Profile}}
}

func (s stateObjects) bucket() string { return tfrun.StateBucket(s.config()) }

// address is where an object is, for a person to read.
func (s stateObjects) address(key string) string {
	switch s.t.Cloud {
	case "gcp":
		return "gs://" + s.bucket() + "/" + key
	case "azure":
		return "https://" + s.bucket() + ".blob.core.windows.net/" + tfrun.AzureStateContainer + "/" + key
	}
	return "s3://" + s.bucket() + "/" + key
}

func (s stateObjects) gcloud(args ...string) []string {
	out := append(slices.Clone(args), "--project="+s.t.Account, "--quiet")
	if s.t.Identity != "" {
		out = append(out, "--account="+s.t.Identity)
	}
	return out
}

func (s stateObjects) az(args ...string) []string {
	return append(slices.Clone(args), "--subscription", s.t.Account, "--only-show-errors")
}

// read is an object's contents; ok is false when there is none.
func (s stateObjects) read(ctx context.Context, key string) (data []byte, ok bool, err error) {
	missing := func(err error) bool {
		text := strings.ToLower(err.Error())
		// gcloud storage says "The following URLs matched no objects or
		// files"; gsutil said "No URLs matched".
		for _, said := range []string{"404", "not found", "nosuchkey", "nosuchbucket", "no urls matched", "matched no objects", "blobnotfound", "containernotfound", "does not exist"} {
			if strings.Contains(text, said) {
				return true
			}
		}
		return false
	}
	var out string
	switch s.t.Cloud {
	case "aws":
		out, err = toolRun(ctx, "aws", awsArgs(s.t, "s3", "cp", "s3://"+s.bucket()+"/"+key, "-")...)
	case "gcp":
		out, err = toolRun(ctx, "gcloud", s.gcloud("storage", "cat", "gs://"+s.bucket()+"/"+key)...)
	case "azure":
		f, ferr := os.CreateTemp("", "differently-object-")
		if ferr != nil {
			return nil, false, ferr
		}
		f.Close()
		defer os.Remove(f.Name())
		if _, err = toolRun(ctx, "az", s.az("storage", "blob", "download", "--account-name", s.bucket(), "--container-name", tfrun.AzureStateContainer,
			"--name", key, "--auth-mode", "login", "--file", f.Name(), "--no-progress", "--overwrite", "--output", "none")...); err == nil {
			b, rerr := os.ReadFile(f.Name())
			out, err = string(b), rerr
		}
	default:
		return nil, false, fmt.Errorf("target %s is on %q, which has no state bucket here", s.t.Name, s.t.Cloud)
	}
	if err != nil {
		if missing(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("could not read %s: %s", s.address(key), firstLine(toolProblem(err)))
	}
	return []byte(out), true, nil
}

// write writes an object from a file only this user can read.
func (s stateObjects) write(ctx context.Context, key string, data []byte) error {
	f, err := os.CreateTemp("", "differently-object-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	switch s.t.Cloud {
	case "aws":
		_, err = toolRun(ctx, "aws", awsArgs(s.t, "s3", "cp", f.Name(), "s3://"+s.bucket()+"/"+key, "--content-type", "application/json", "--only-show-errors")...)
	case "gcp":
		_, err = toolRun(ctx, "gcloud", s.gcloud("storage", "cp", f.Name(), "gs://"+s.bucket()+"/"+key)...)
	case "azure":
		_, err = toolRun(ctx, "az", s.az("storage", "blob", "upload", "--account-name", s.bucket(), "--container-name", tfrun.AzureStateContainer,
			"--name", key, "--auth-mode", "login", "--file", f.Name(), "--overwrite", "--no-progress", "--output", "none")...)
	default:
		return fmt.Errorf("target %s is on %q, which has no state bucket here", s.t.Name, s.t.Cloud)
	}
	if err != nil {
		return fmt.Errorf("could not write %s: %s", s.address(key), firstLine(toolProblem(err)))
	}
	return nil
}

// --- Planning, in diff and apply.

// healthJobWork is one target's job as this release would make it.
type healthJobWork struct {
	spec     healthjob.Spec
	setup    healthSetup
	objects  stateObjects
	files    map[string][]byte
	cfg      tfrun.Config
	approval healthApproval
}

// planHealthJobs plans the health job of each target where a stack runs on
// a container service, from every stack of the file. A target with a
// stack that could not be planned is left alone: apply refuses until it
// can be, and the job's stacks are never narrowed by a stack that could
// not be read.
func planHealthJobs(ctx context.Context, m *manifest.Manifest, file string, works map[string]*stackWork) []planned {
	byTarget := map[string][]*stackWork{}
	unread := map[string]bool{}
	// Every stack in the file counts: one that was not planned, or not
	// read, keeps its target's job as it is, because a job planned from
	// some of a target's stacks would drop the others.
	for name, s := range m.Stacks {
		w := works[name]
		if w == nil {
			unread[s.Target] = true
			continue
		}
		if onContainerService(w.choice.Platform) {
			byTarget[w.at.Target] = append(byTarget[w.at.Target], w)
		}
	}
	var items []planned
	for _, target := range sortedKeysOf(byTarget) {
		if unread[target] {
			continue
		}
		if stackApplierHoldsSecretsRole {
			// The bootstrap's runner may assign no role but Key Vault
			// Secrets User, and the job's identity needs others. A person
			// makes it; the runner never widens its own approval.
			fmt.Fprintf(stackProgress, "  The health job of target %s is not made by the bootstrap's runner, which may give no identity the roles it takes: run differently apply as a person to make it.\n", target)
			continue
		}
		item, ok := planHealthJob(ctx, m, file, target, byTarget[target])
		if ok {
			items = append(items, item)
		}
	}
	return items
}

// healthJobImage is the image the job runs, by digest, or why there is
// none: "" with no error in a development build, which has no published
// image unless DIFFERENTLY_UPDATER_IMAGE names one.
func healthJobImage(ctx context.Context, cloud string) (string, error) {
	if os.Getenv("DIFFERENTLY_UPDATER_IMAGE") == "" && developmentBuild() {
		return "", nil
	}
	image, note, err := pinnedUpdaterImage(ctx, nil, cloud)
	if err != nil {
		return "", fmt.Errorf("health job: %s", strings.TrimPrefix(err.Error(), "updates: "))
	}
	if note != "" {
		return "", fmt.Errorf("health job: the image %s is fixed by tag only; set DIFFERENTLY_UPDATER_IMAGE to repository@sha256:…", image)
	}
	return image, nil
}

func planHealthJob(ctx context.Context, m *manifest.Manifest, file, target string, ws []*stackWork) (planned, bool) {
	item := planned{Kind: "health job", Name: target}
	blocked := func(err error) (planned, bool) {
		item.Action, item.Details = actBlocked, strings.Split(strings.TrimPrefix(err.Error(), "health job: "), "\n")
		return item, true
	}
	job, err := readHealthJobWork(ctx, m, file, target, ws)
	if err != nil {
		return blocked(err)
	}
	if job == nil {
		return item, false
	}
	data, had, err := job.objects.read(ctx, healthjob.ApprovalKey)
	if err != nil {
		return blocked(fmt.Errorf("health job: %w", err))
	}
	var was healthApproval
	if had {
		if err := json.Unmarshal(data, &was); err != nil {
			return blocked(fmt.Errorf("health job: %s is not what Differently wrote: %w", job.objects.address(healthjob.ApprovalKey), err))
		}
	}
	now := job.approval
	if had && was.Config == now.Config && !rights.Compare(now.Approved, was.Approved).Widens() {
		return item, false
	}
	service := job.spec.Service().Title()
	what := map[string]string{"aws": "an ECS task that EventBridge Scheduler runs", "gcp": "a Cloud Run job that Cloud Scheduler starts", "azure": "a Container Apps job with a schedule trigger"}[job.spec.Target.Cloud]
	if !had {
		item.Action = actCreate
		item.Details = append(item.Details,
			fmt.Sprintf("%s, every %d minutes, reads the health of %s on %s and writes it beside each stack's state (%s)",
				what, healthjob.EveryMinutes, stackList(now.Stacks), service, job.objects.address("stacks/STACK/health.json")))
		item.Details = append(item.Details, job.feedWords()...)
		item.Details = append(item.Details, fmt.Sprintf("it runs %s as an identity of its own, which may only:", now.Image))
		for _, g := range now.Approved.Grants {
			item.Details = append(item.Details, "  "+g.Words())
		}
	} else {
		item.Action = actChange
		d := rights.Compare(now.Approved, was.Approved)
		if d.Widens() {
			item.Details = append(item.Details, "this release needs rights its approval did not give the job's identity; applying approves them:")
			for _, line := range d.Lines() {
				item.Details = append(item.Details, "  "+line)
			}
		}
		for _, g := range d.Unused {
			item.Details = append(item.Details, "no longer needs, and loses: "+g.Words())
		}
		if !slices.Equal(was.Stacks, now.Stacks) {
			item.Details = append(item.Details, fmt.Sprintf("watches %s (was %s)", stackList(now.Stacks), stackList(was.Stacks)))
		}
		if !slices.Equal(was.Updates, now.Updates) {
			item.Details = append(item.Details, job.feedWords()...)
		}
		if was.Image != now.Image {
			item.Details = append(item.Details, fmt.Sprintf("runs Differently %s, %s (was %s)", now.Release, now.Image, orNothingWords(was.Image)))
		}
		if len(item.Details) == 0 {
			item.Details = append(item.Details, "its configuration changed; apply writes it again")
		}
	}
	item.steps = []step{{run: job.apply}}
	return item, true
}

func orNothingWords(s string) string {
	if s == "" {
		return "nothing"
	}
	return s
}

func stackList(stacks []string) string {
	if len(stacks) == 1 {
		return "stack " + stacks[0]
	}
	return "stacks " + strings.Join(stacks, ", ")
}

// readHealthJobWork is the target's job as this release makes it, nil in
// a development build without an image.
func readHealthJobWork(ctx context.Context, m *manifest.Manifest, file, target string, ws []*stackWork) (*healthJobWork, error) {
	f, err := infraFromManifest(m)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(f.Targets, func(t infraTarget) bool { return t.Name == target })
	if i < 0 {
		return nil, fmt.Errorf("health job: target %s is not one of the file's targets", target)
	}
	t := f.Targets[i]
	image, err := healthJobImage(ctx, t.Cloud)
	if err != nil || image == "" {
		return nil, err
	}
	sort.Slice(ws, func(a, b int) bool { return ws[a].name < ws[b].name })
	job := &healthJobWork{objects: stateObjects{installation: m.Installation, t: t}}
	job.setup = healthSetup{Format: healthSetupFormat, Installation: m.Installation,
		Target: healthTarget{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location, ResourceGroup: t.ResourceGroup, Tenant: t.Tenant}}
	spec := healthjob.Spec{Installation: m.Installation, Image: image, Bucket: job.objects.bucket(),
		Target: healthjob.Target{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location, ResourceGroup: t.ResourceGroup, Tenant: t.Tenant}}
	for _, w := range ws {
		if w.choice.Platform != platform.Service(t.Cloud) {
			return nil, fmt.Errorf("health job: stack %s runs on %s, and target %s is on %s", w.name, w.choice.Platform.Title(), t.Name, t.Cloud)
		}
		hs := healthStackOf(w)
		if hs.Updates != nil {
			spec.Updates = append(spec.Updates, w.name)
		}
		job.setup.Stacks = append(job.setup.Stacks, hs)
		spec.Stacks = append(spec.Stacks, w.name)
	}
	at := ws[0].at
	switch t.Cloud {
	case "aws":
		spec.Cluster, job.setup.ECSCluster = at.ECS.cluster, at.ECS.cluster
		n, err := ecsNetwork(ctx, at.ECS)
		if err != nil {
			return nil, fmt.Errorf("health job: %w", err)
		}
		spec.VPC, spec.Subnets = n.VPC, n.PrivateSubnets
	case "gcp":
		spec.Region, job.setup.Region, job.setup.ProjectNumber = at.Cloud.Region, at.Cloud.Region, at.Cloud.Number
	case "azure":
		spec.Environment, spec.EnvironmentGroup = at.ContainerApps.env.Name, at.ContainerApps.env.ResourceGroup
	}
	approved, err := healthjob.Rights(spec)
	if err != nil {
		return nil, fmt.Errorf("health job: %w", err)
	}
	approved.Release = version.Version
	job.setup.Approved = approved
	setup, err := json.Marshal(job.setup)
	if err != nil {
		return nil, err
	}
	spec.Setup = string(setup)
	main, err := healthjob.Render(spec)
	if err != nil {
		return nil, fmt.Errorf("health job: %w", err)
	}
	job.spec = spec
	cache, err := manifest.CacheDir(file)
	if err != nil {
		return nil, err
	}
	job.cfg = tfrun.Config{Installation: m.Installation, Target: job.objects.config().Target, Key: healthjob.StateKey,
		Dir: filepath.Join(cache, "health", t.Name), What: "the health job of target " + t.Name}
	backend, err := tfrun.Backend(job.cfg)
	if err != nil {
		return nil, err
	}
	job.files = map[string][]byte{tfrun.MainFile: main, tfrun.BackendFile: backend}
	sum := sha256.Sum256(main)
	job.approval = healthApproval{Release: version.Version, Image: image, Stacks: spec.Stacks, Updates: spec.Updates, Config: "sha256:" + hex.EncodeToString(sum[:]), Approved: approved}
	return job, nil
}

// healthStackOf is a stack as the job is given it: with its range and
// feed when it has a version range, the only stacks an update can be
// ready for.
func healthStackOf(w *stackWork) healthStack {
	hs := healthStack{Name: w.name, Platform: w.choice.Platform, Namespace: w.at.Namespace}
	if chart.IsRange(w.stack.Version) {
		hs.Updates = &healthUpdates{Range: w.stack.Version, Release: w.stack.Release}
		if u := w.stack.Updates; u != nil {
			hs.Updates.Feed, hs.Updates.Keys, hs.Updates.Channel = u.Feed, u.Keys, u.Channel
		}
	}
	return hs
}

// feedWords say what the job reads outside the account: the signed feed
// of each stack with a version range, and that it only says what is ready.
func (j *healthJobWork) feedWords() []string {
	if len(j.spec.Updates) == 0 {
		return []string{"it calls nothing outside the account"}
	}
	var feeds []string
	for _, st := range j.setup.Stacks {
		if u := st.Updates; u != nil {
			feed := u.Feed
			if feed == "" {
				feed = "the feed its chart names"
			}
			feeds = append(feeds, st.Name+": "+feed)
		}
	}
	return []string{
		fmt.Sprintf("for %s it also reads the signed update feed (%s), checks it as differently update does, and says when an update is ready; it never updates a stack, and calls nothing else outside the account",
			stackList(j.spec.Updates), strings.Join(feeds, "; ")),
	}
}

// apply makes the job as diff showed it, then records what was approved.
func (j *healthJobWork) apply(ctx context.Context) error {
	say := func(format string, a ...any) { fmt.Fprintf(stackProgress, "  "+format+"\n", a...) }
	if err := applyConfig(ctx, j.cfg, j.files, false, say); err != nil {
		return err
	}
	a := j.approval
	a.At = timeNow().UTC().Format(time.RFC3339)
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return j.objects.write(ctx, healthjob.ApprovalKey, append(b, '\n'))
}

// --- The job.

func healthCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "health", Hidden: true, Short: "What a target's health job runs"}
	cmd.AddCommand(&cobra.Command{
		Use:   "record",
		Short: "Read the health of a target's stacks and write it beside each stack's state",
		Long: "What a target's health job runs on its container service, every " + fmt.Sprint(healthjob.EveryMinutes) + " minutes. It reads its setup from " +
			healthjob.SetupVariable + ", which differently apply wrote, checks that the rights this release needs are the ones a person approved, " +
			"then calls each stack's platform for its health and writes it to the target's state bucket.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runHealthJob(cmd.Context(), os.Getenv(healthjob.SetupVariable))
		},
	})
	return cmd
}

func readHealthSetup(raw string) (healthSetup, error) {
	var s healthSetup
	if strings.TrimSpace(raw) == "" {
		return s, fmt.Errorf("the health job was given no setup in %s; differently apply gives it", healthjob.SetupVariable)
	}
	if err := strictJSON([]byte(raw), &s); err != nil {
		return s, fmt.Errorf("the health job's setup cannot be read: %w", err)
	}
	if s.Format != healthSetupFormat {
		return s, fmt.Errorf("the health job's setup is format %d, and this release reads format %d: run differently apply", s.Format, healthSetupFormat)
	}
	if len(s.Stacks) == 0 {
		return s, errors.New("the health job's setup names no stack")
	}
	return s, nil
}

func (s healthSetup) infraTarget() infraTarget {
	return infraTarget{Name: s.Target.Name, Cloud: s.Target.Cloud, Account: s.Target.Account, Location: s.Target.Location,
		ResourceGroup: s.Target.ResourceGroup, Tenant: s.Target.Tenant}
}

// spec is the job as its setup says it, for the rights its release needs.
func (s healthSetup) spec() healthjob.Spec {
	objects := stateObjects{installation: s.Installation, t: s.infraTarget()}
	spec := healthjob.Spec{Installation: s.Installation, Bucket: objects.bucket(), Cluster: s.ECSCluster, Region: s.Region,
		Target: healthjob.Target{Name: s.Target.Name, Cloud: s.Target.Cloud, Account: s.Target.Account, Location: s.Target.Location, ResourceGroup: s.Target.ResourceGroup, Tenant: s.Target.Tenant}}
	for _, st := range s.Stacks {
		spec.Stacks = append(spec.Stacks, st.Name)
		if st.Updates != nil {
			spec.Updates = append(spec.Updates, st.Name)
		}
	}
	sort.Strings(spec.Stacks)
	sort.Strings(spec.Updates)
	return spec
}

// place is where a stack runs, as its setup says, without a setup file and
// without calling the cloud.
func (s healthSetup) place(st healthStack) (stackPlatform, stackPlace, error) {
	p, ok := stackPlatforms[st.Platform]
	if !ok || !onContainerService(st.Platform) || st.Platform != platform.Service(s.Target.Cloud) {
		return nil, stackPlace{}, fmt.Errorf("stack %s is on %q, which the health job of a target on %s does not read", st.Name, st.Platform, s.Target.Cloud)
	}
	t := s.infraTarget()
	at := stackPlace{Platform: st.Platform, Stack: st.Name, Namespace: st.Namespace, Target: t.Name}
	switch st.Platform {
	case platform.ECS:
		at.ECS = &ecsPlace{installation: s.Installation, target: t, cluster: s.ECSCluster}
	case platform.CloudRun:
		c := &cloudPlace{Installation: s.Installation, Target: tfrun.Target{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location},
			Number: s.ProjectNumber, Region: s.Region}
		at.Cloud = c
	case platform.ContainerApps:
		cache, err := os.MkdirTemp("", "differently-health-")
		if err != nil {
			return nil, stackPlace{}, err
		}
		at.ContainerApps = &caFound{target: t,
			engine: &needs.Engine{CacheDir: cache, Run: toolRunner, Progress: stackProgress},
			req: needs.Request{Installation: s.Installation, Stack: st.Name, Platform: platform.ContainerApps,
				Target: needs.Target{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location, ResourceGroup: t.ResourceGroup, Tenant: t.Tenant}}}
	}
	return p, at, nil
}

// signInAsJob signs the Azure CLI in as the job's managed identity. The AWS
// CLI takes the task role, and gcloud the job's service account, without
// one.
func signInAsJob(ctx context.Context, cloud string) error {
	client := os.Getenv("AZURE_CLIENT_ID")
	if cloud != "azure" || client == "" {
		return nil
	}
	if _, err := toolRun(ctx, "az", "login", "--identity", "--client-id", client, "--allow-no-subscriptions", "--output", "none"); err != nil {
		return fmt.Errorf("az could not sign in as the health job's managed identity: %s", firstLine(toolProblem(err)))
	}
	return nil
}

// runHealthJob is the job: it checks its rights, then reads and writes
// each stack's health. A stack whose health could not be read is recorded
// with the reason, and the job fails after the others are written.
func runHealthJob(ctx context.Context, raw string) error {
	s, err := readHealthSetup(raw)
	if err != nil {
		return err
	}
	if err := signInAsJob(ctx, s.Target.Cloud); err != nil {
		return err
	}
	objects := stateObjects{installation: s.Installation, t: s.infraTarget()}
	now := timeNow().UTC().Format(time.RFC3339)
	write := func(r healthRecord) error {
		r.Format, r.Checked, r.Release, r.EveryMinutes = 1, now, version.Version, healthjob.EveryMinutes
		if r.Services == nil {
			r.Services = []serviceHealth{}
		}
		b, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return err
		}
		return objects.write(ctx, healthjob.RecordKey(r.Stack), append(b, '\n'))
	}
	needed, err := healthjob.Rights(s.spec())
	if err != nil {
		return err
	}
	needed.Release = version.Version
	if d := rights.Compare(needed, s.Approved); d.Widens() {
		was := "no rights recorded"
		if s.Approved.Holder != "" {
			was = "the rights differently apply " + orUnknown(s.Approved.Release) + " gave it"
		}
		refused := fmt.Sprintf("this release (%s) needs rights the health job's identity on target %s was not given (%s): %s. Nothing was read. The job never widens its own rights: a person approves them by running differently apply, which shows them under health job/%s",
			version.Version, s.Target.Name, was, strings.Join(d.Lines(), "; "), s.Target.Name)
		// The records are the job's own and within what was approved: a
		// person reading status sees why nothing new was read.
		for _, st := range s.Stacks {
			if err := write(healthRecord{Stack: st.Name, Platform: st.Platform, Refused: refused}); err != nil {
				fmt.Fprintln(os.Stderr, "differently:", err)
			}
		}
		return errors.New(refused)
	}
	var failed []string
	for _, st := range s.Stacks {
		r := healthRecord{Stack: st.Name, Platform: st.Platform}
		p, at, err := s.place(st)
		if err == nil {
			var h stackHealth
			if h, err = p.Health(ctx, at); err == nil {
				r.Services = h.Services
			}
			if st.Updates != nil {
				r.Update, r.UpdateProblem = s.updateReady(ctx, objects, p, at, st)
			}
		}
		if err != nil {
			r.Problem = firstLine(err.Error())
			failed = append(failed, st.Name+": "+r.Problem)
		}
		if err := write(r); err != nil {
			failed = append(failed, st.Name+": "+err.Error())
		}
		fmt.Fprintf(os.Stdout, "%s: %s\n", st.Name, healthWords(r))
		if r.Update != nil {
			fmt.Fprintf(os.Stdout, "%s: %s\n", st.Name, r.Update.words())
		}
		if r.UpdateProblem != "" {
			fmt.Fprintf(os.Stdout, "%s: %s\n", st.Name, updateProblemWords(r.UpdateProblem))
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the health of %s", strings.Join(failed, "; "))
	}
	return nil
}

// updateReady is the newest version a ranged stack's signed feed lets it
// take now, chosen as differently update chooses: the feed's signature,
// expiry and sequence checked before anything else, then within the range
// and the channel, newer than the version installed, not held, and where
// the release's rollout has reached this installation. It reads the
// stack's update record, never writes it, and fetches no chart: the
// chart's digest and its own update rules are checked by the update.
func (s healthSetup) updateReady(ctx context.Context, objects stateObjects, p stackPlatform, at stackPlace, st healthStack) (*healthUpdate, string) {
	u := st.Updates
	r, err := chart.ParseRange(u.Range)
	if err != nil {
		return nil, firstLine(err.Error())
	}
	rec := updateRecord{stack: st.Name, objects: &objects}
	store, err := rec.read(ctx)
	if err != nil {
		return nil, firstLine(err.Error())
	}
	if store == nil {
		store = &updateStore{}
	}
	stack := chart.Stack{Release: u.Release, Version: u.Range, Updates: &chart.StackUpdates{Feed: u.Feed, Keys: u.Keys, Channel: u.Channel}}
	feed, err := readFeed(ctx, stack, store)
	if err != nil {
		return nil, firstLine(err.Error())
	}
	if feed == nil {
		return nil, "" // it trusts no feed: nothing proves a version is the publisher's
	}
	installed, err := p.Installed(ctx, at, "")
	if err != nil {
		return nil, firstLine(err.Error())
	}
	if installed == nil || installed.version == "" {
		return nil, ""
	}
	seed, err := rec.seed(ctx)
	if err != nil {
		return nil, firstLine(err.Error())
	}
	take, _ := feed.Candidates(updates.Want{Range: r, Channel: u.Channel, Installed: installed.version, Held: setOf(store.Held), Seed: seed})
	if len(take) == 0 {
		return nil, ""
	}
	address, _, _ := trustOf(stack, store)
	return &healthUpdate{Version: strings.TrimPrefix(take[0].Version, "v"), Installed: installed.version, Feed: address}, ""
}

// healthWords is a record's health in a few words.
func healthWords(r healthRecord) string {
	switch {
	case r.Refused != "":
		return "not read: the health job stopped, because " + r.Refused
	case r.Problem != "":
		return "could not be read: " + r.Problem
	case len(r.Services) == 0:
		return "nothing deployed"
	}
	if down := (stackHealth{Services: r.Services}).Down(); len(down) > 0 {
		return "not healthy: " + strings.Join(down, ", ")
	}
	return "healthy: " + plural(len(r.Services), "service", "services") + ", all ready"
}

// readHealthRecord reads a stack's health record; nil when the job never
// wrote one.
func readHealthRecord(ctx context.Context, m *manifest.Manifest, at stackPlace) (*healthRecord, error) {
	f, err := infraFromManifest(m)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(f.Targets, func(t infraTarget) bool { return t.Name == at.Target })
	if i < 0 {
		return nil, fmt.Errorf("target %s is not one of the file's targets", at.Target)
	}
	objects := stateObjects{installation: m.Installation, t: f.Targets[i]}
	data, ok, err := objects.read(ctx, healthjob.RecordKey(at.Stack))
	if err != nil || !ok {
		return nil, err
	}
	var r healthRecord
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&r); err != nil {
		return nil, fmt.Errorf("%s is not what the health job wrote: %w", objects.address(healthjob.RecordKey(at.Stack)), err)
	}
	return &r, nil
}

// healthAge says how old a record is and whether the job has stopped
// writing: three of its runs missed.
func healthAge(r *healthRecord, now time.Time) (age time.Duration, stale bool) {
	at, err := time.Parse(time.RFC3339, r.Checked)
	if err != nil {
		return 0, true
	}
	every := time.Duration(max(r.EveryMinutes, 1)) * time.Minute
	age = now.Sub(at)
	return age, age > 3*every
}
