package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/healthjob"
)

// differently status says how each stack is doing. A stack on a container
// service is read from what the target's health job last wrote beside its
// state; a stack on a cluster is read from the cluster, as update reads it.

// stackStatus is one stack's line of status.
type stackStatus struct {
	Stack    string        `json:"stack"`
	Platform platform.Name `json:"platform,omitempty"`
	Where    string        `json:"where,omitempty"`
	// Source is where the health was read: "health job" or "live".
	Source string `json:"source,omitempty"`
	// State is healthy, not-healthy, none (nothing deployed), stale (the
	// job stopped writing), no-reading (the job never wrote), refused (the
	// job stopped for rights) or unknown (it could not be read).
	State    string          `json:"state"`
	Text     string          `json:"text"`
	Checked  string          `json:"checked,omitempty"`
	Services []serviceHealth `json:"services,omitempty"`
	// Update is an update the health job found ready in the stack's
	// signed feed, which nothing takes on its own; UpdateProblem why the
	// job could not read the feed.
	Update        *healthUpdate `json:"update,omitempty"`
	UpdateProblem string        `json:"updateProblem,omitempty"`
	// DNS is each DNS entry that names the stack: whether its provider
	// still holds every record, read as cloud dns diff reads it.
	DNS []dnsEntryState `json:"dns,omitempty"`
	// Open is where to open the stack and the chart's first-run steps, as
	// apply says them once it deploys (stack_next.go): nil when nothing
	// is deployed.
	Open *stackNext `json:"open,omitempty"`
	// Waiting are the newer versions the last update or check left for a
	// person, from the stack's update record: why, and what to do, as
	// differently update -o json gives them. UpdateChecked is when that
	// check ran; LastUpdate what the last update did; DowntimeAccepted
	// downtime a person accepted for the updater; UpdateRecordProblem why
	// the record could not be read.
	Waiting             []updateHold        `json:"waiting,omitempty"`
	UpdateChecked       string              `json:"updateChecked,omitempty"`
	LastUpdate          *updateResult       `json:"lastUpdate,omitempty"`
	DowntimeAccepted    *downtimeAcceptance `json:"downtimeAccepted,omitempty"`
	UpdateRecordProblem string              `json:"updateRecordProblem,omitempty"`
	// UpdaterCopyOlder says the updater in the cluster was given an older
	// setup file than this one, which the next apply refreshes.
	UpdaterCopyOlder bool `json:"updaterCopyOlder,omitempty"`
	// SignIn is the sign-in that kept the stack from being read, and the
	// commands that give it.
	SignIn *signInError `json:"signIn,omitempty"`
}

func statusCmd() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "status [STACK...]",
		Short: "Say how each stack is doing, from its health job or its cluster",
		Long: `Says how each stack in the setup file is doing: each service's ready and
desired replicas, and when that was read.

A stack on a cluster is read from the cluster. A stack on a container
service (Amazon ECS, Cloud Run, Container Apps) is read from what its
target's health job last wrote beside the stack's state, in the target's
state bucket. differently apply makes that job, and it runs every ` + fmt.Sprint(healthjob.EveryMinutes) + `
minutes. Reading its record takes only read access to the bucket. A reading
three runs old is called stale.

For a stack with a version range the job also reads its signed feed, and
status says when an update is ready. Status does not take the update.
differently update does.

For a stack with a version range or an updates block, status also reads the
stack's update record, on a cluster too, and says each newer version the
last update or check left for a person: why, and the steps and the command
that move it on, the same as differently update -o json gives under
"waiting".

For each DNS entry that names a stack, status reads the entry's provider as
differently cloud dns diff does and says whether every record matches. A
provider it cannot read, without its token or sign-in, is unknown, and never
makes the stack fail.

For each deployed stack, status says what next, as apply does once it
deploys: the stack's addresses, each tried once over HTTPS with the first
that answers marked, and the first-run steps its chart describes. A step
that reads a Secret key gives the command that reads it with your own
access; status never reads or prints the value. With -o json this is the
"open" field. It never makes status fail.

Status changes nothing. It exits 1 when a stack is not healthy or could not
be read, or when a DNS entry's records differ.

` + docsBase + `stacks/platforms/#health-rollback-and-status`,
		RunE: func(cmd *cobra.Command, args []string) error {
			file, err := setupFilePath(cmd, "file")
			if err != nil {
				return err
			}
			d, err := readApplyFile(file)
			if err != nil {
				return err
			}
			if d.manifest == nil || len(d.manifest.Stacks) == 0 {
				return fmt.Errorf("%s has no stacks", file)
			}
			for _, a := range args {
				if _, ok := d.manifest.Stacks[a]; !ok {
					return fmt.Errorf("%s has no stack %s", file, a)
				}
			}
			out := readStatuses(cmd.Context(), d.manifest, file, args, timeNow())
			if flagOutput == "json" {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				if err := enc.Encode(statusAnswers(out, fileArgs(cmd, file))); err != nil {
					return err
				}
			} else {
				printStatuses(cmd.OutOrStdout(), out)
			}
			var bad, differ, problems []string
			for _, s := range out {
				if s.State != "healthy" && s.State != "none" {
					bad = append(bad, s.Stack)
				}
				for _, d := range s.DNS {
					if d.State == dnsDiffers {
						differ = append(differ, d.Entry)
					}
				}
			}
			if len(bad) > 0 {
				problems = append(problems, "not healthy, or not read: "+strings.Join(bad, ", "))
			}
			if len(differ) > 0 {
				problems = append(problems, "DNS entries whose records differ: "+strings.Join(differ, ", "))
			}
			if len(problems) > 0 {
				cmd.SilenceUsage = true
				return errors.New(strings.Join(problems, "; "))
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", defaultApplyFile, "the setup file (default: the installation's differently.yaml)")
	return cmd
}

// readStatuses reads each stack, or those named, in the file's order.
func readStatuses(ctx context.Context, m *manifest.Manifest, file string, only []string, now time.Time) []stackStatus {
	var out []stackStatus
	for _, name := range manifest.Names(m.Stacks) {
		if len(only) > 0 && !slices.Contains(only, name) {
			continue
		}
		out = append(out, readStatus(ctx, m, file, name, now))
	}
	return out
}

func readStatus(ctx context.Context, m *manifest.Manifest, file, name string, now time.Time) stackStatus {
	var p stackPlatform
	var at stackPlace
	// The target's cloud sign-in first: without it nothing below is read.
	err := stackSignIn(ctx, m, name)
	if err == nil {
		p, at, err = locateStack(ctx, m, file, name)
	}
	s := readStackHealth(ctx, m, name, p, at, err, now)
	if err == nil {
		s.Open = readStackNext(ctx, m, file, name, p, at)
		readStackWaiting(ctx, m, name, at, &s)
		s.UpdaterCopyOlder, _ = updaterCopyOlder(ctx, m, file, name, at)
	}
	s.DNS = readStackDNS(ctx, m, name, func(ctx context.Context) (stackRecords, error) {
		if err != nil {
			return stackRecords{}, fmt.Errorf("the stack could not be located: %w", err)
		}
		return stackRecordsAt(ctx, p, at)
	})
	return s
}

// readStackWaiting reads what the stack's update record says waits for a
// person, for a stack with a range or an updates block. A record that
// cannot be read is said, and never fails the status.
func readStackWaiting(ctx context.Context, m *manifest.Manifest, name string, at stackPlace, s *stackStatus) {
	entry := m.Stacks[name]
	if !chart.IsRange(entry.Version) && entry.Updates == nil {
		return
	}
	rec, err := updateRecordAt(m, at)
	if err != nil {
		s.UpdateRecordProblem = firstLine(err.Error())
		return
	}
	st, err := rec.read(ctx)
	switch {
	case err != nil:
		s.UpdateRecordProblem = firstLine(err.Error())
		return
	case st == nil:
		return
	}
	s.Waiting, s.LastUpdate, s.DowntimeAccepted = st.Waiting, st.Last, st.DowntimeAccepted
	if st.Checked != nil {
		s.UpdateChecked = st.Checked.UTC().Format(time.RFC3339)
	}
}

// waitingLines are the holds as status and the console say them: a
// version whose downtime a person already accepted for the updater says
// that instead of asking again.
func waitingLines(waiting []updateHold, accepted *downtimeAcceptance) []string {
	var out []string
	said := false
	for _, h := range waiting {
		if accepted.coversHold(h) {
			out = append(out, accepted.words())
			said = true
			continue
		}
		out = append(out, h.lines()...)
	}
	// Accepted before the updater recorded any hold of that version.
	if !said && accepted.stands(waiting) {
		out = append(out, accepted.words())
	}
	return out
}

// readStackDNS reads each DNS entry that names the stack, in the file's
// order. The stack's records are read once, for all of them.
func readStackDNS(ctx context.Context, m *manifest.Manifest, stack string, records func(context.Context) (stackRecords, error)) []dnsEntryState {
	var read bool
	var r stackRecords
	var rerr error
	once := func(ctx context.Context) (stackRecords, error) {
		if !read {
			read = true
			r, rerr = records(ctx)
		}
		return r, rerr
	}
	var out []dnsEntryState
	for _, name := range manifest.Names(m.DNS) {
		if m.DNS[name].Stack != stack {
			continue
		}
		s, err := dnsEntry(m, name)
		if err != nil {
			out = append(out, dnsEntryState{Entry: name, Stack: stack, Provider: s.Provider, Zone: s.Zone, State: dnsUnknown, Text: firstLine(err.Error())})
			continue
		}
		out = append(out, readDNSState(ctx, name, s, once))
	}
	return out
}

// readStackHealth is a located stack's health: from the cluster on a cluster,
// from the health job's record on a container service.
func readStackHealth(ctx context.Context, m *manifest.Manifest, name string, p stackPlatform, at stackPlace, err error, now time.Time) stackStatus {
	s := stackStatus{Stack: name}
	read := kubeUse{Namespace: stackNamespace(name, m.Stacks[name])}
	err = kubeAccess(ctx, err, read)
	if signIn := asSignIn(err); signIn != nil {
		s.State, s.Text, s.SignIn = "unknown", "could not be read: "+signIn.Problem, signIn
		return s
	}
	if err != nil {
		s.State, s.Text = "unknown", "could not be located: "+firstLine(err.Error())
		return s
	}
	s.Platform, s.Where = at.Platform, at.Where
	if !onContainerService(at.Platform) {
		s.Source = "live"
		h, err := p.Health(ctx, at)
		err = kubeAccess(ctx, err, read)
		if signIn := asSignIn(err); signIn != nil {
			s.State, s.Text, s.SignIn = "unknown", "could not be read: "+signIn.Problem, signIn
			return s
		}
		if err != nil {
			s.State, s.Text = "unknown", "could not be read: "+firstLine(err.Error())
			return s
		}
		r := healthRecord{Services: h.Services}
		s.Services, s.State, s.Text = h.Services, recordState(r), healthWords(r)
		return s
	}
	s.Source = "health job"
	r, err := readHealthRecord(ctx, m, at)
	if err != nil {
		s.State, s.Text = "unknown", firstLine(err.Error())
		return s
	}
	if r == nil {
		s.State = "no-reading"
		s.Text = noReadingWords(at.Target)
		return s
	}
	s.Checked, s.Services = r.Checked, r.Services
	age, stale := healthAge(r, now)
	s.State, s.Text = recordState(*r), healthWords(*r)
	if !stale {
		s.Update, s.UpdateProblem = r.Update, r.UpdateProblem
	}
	if stale {
		s.State = "stale"
		s.Text = staleWords(age, *r, m.Installation, at) + ". It said: " + healthWords(*r)
	}
	return s
}

// noReadingWords and staleWords are what `differently status` and the
// console's Health tab both say of a health job that has written nothing,
// or has stopped writing: the same words in both, so the two cannot differ.
func noReadingWords(target string) string {
	return fmt.Sprintf("no reading yet from the health job of target %s, which writes one every %d minutes once differently apply has made it", target, healthjob.EveryMinutes)
}

func staleWords(age time.Duration, r healthRecord, installation string, at stackPlace) string {
	return fmt.Sprintf("the last reading is %s old, and the health job runs every %d minutes, so it has stopped writing. Its runs are in %s",
		durationWords(age), r.EveryMinutes, jobRunsWhere(at.Platform, installation, at.Target))
}

// sentence is words from a status line as a sentence of a page.
func sentence(words string) string {
	if words == "" {
		return ""
	}
	words = strings.ToUpper(words[:1]) + words[1:]
	if !strings.HasSuffix(words, ".") {
		words += "."
	}
	return words
}

// recordState is a record's state, before its age is weighed.
func recordState(r healthRecord) string {
	switch {
	case r.Refused != "":
		return "refused"
	case r.Problem != "":
		return "unknown"
	case len(r.Services) == 0:
		return "none"
	case len((stackHealth{Services: r.Services}).Down()) > 0:
		return "not-healthy"
	}
	return "healthy"
}

// jobRunsWhere is where a person finds the job's runs and logs. The log
// group is the one the job's Terraform names (healthjob).
func jobRunsWhere(p platform.Name, installation, target string) string {
	switch p {
	case platform.ECS:
		return "the ECS cluster's stopped tasks and the CloudWatch log group /differently/" + installation + "/" + target + "/health"
	case platform.CloudRun:
		return "the Cloud Run job's executions"
	case platform.ContainerApps:
		return "the Container Apps job's execution history"
	}
	return "the platform"
}

// durationWords says a duration to the nearest sensible unit.
func durationWords(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return plural(int(d/time.Minute), "minute", "minutes")
	case d < 48*time.Hour:
		return plural(int(d/time.Hour), "hour", "hours")
	}
	return plural(int(d/(24*time.Hour)), "day", "days")
}

func printStatuses(w io.Writer, out []stackStatus) {
	for _, s := range out {
		where := ""
		if s.Where != "" {
			where = " on " + s.Where
		}
		fmt.Fprintf(w, "%s%s: %s\n", s.Stack, where, s.Text)
		if s.SignIn != nil {
			for _, line := range strings.Split(s.SignIn.Fix(), "\n") {
				fmt.Fprintf(w, "  %s\n", line)
			}
		}
		if s.Checked != "" {
			if at, err := time.Parse(time.RFC3339, s.Checked); err == nil {
				fmt.Fprintf(w, "  read by the health job %s ago, at %s\n", durationWords(timeNow().Sub(at)), at.UTC().Format("2006-01-02 15:04 UTC"))
			}
		}
		for _, svc := range s.Services {
			fmt.Fprintf(w, "  %s: %d of %d ready\n", svc.Name, min(svc.Ready, svc.Desired), svc.Desired)
		}
		if s.Update != nil && !slices.ContainsFunc(s.Waiting, func(h updateHold) bool { return h.Version == s.Update.Version }) {
			fmt.Fprintf(w, "  %s\n", s.Update.words())
		}
		for _, l := range waitingLines(s.Waiting, s.DowntimeAccepted) {
			fmt.Fprintf(w, "  %s\n", l)
		}
		if s.LastUpdate != nil {
			fmt.Fprintf(w, "  %s\n", s.LastUpdate.line())
		}
		if at, err := time.Parse(time.RFC3339, s.UpdateChecked); err == nil && len(s.Waiting) > 0 {
			fmt.Fprintf(w, "  from the update record, as the last update or check left it %s ago, at %s\n", durationWords(timeNow().Sub(at)), at.UTC().Format("2006-01-02 15:04 UTC"))
		}
		if s.UpdateRecordProblem != "" {
			fmt.Fprintf(w, "  the update record could not be read: %s\n", s.UpdateRecordProblem)
		}
		if s.UpdaterCopyOlder {
			fmt.Fprintf(w, "  %s\n", updaterCopyWords(s.Stack))
		}
		if s.UpdateProblem != "" {
			fmt.Fprintf(w, "  %s\n", updateProblemWords(s.UpdateProblem))
		}
		for _, d := range s.DNS {
			fmt.Fprintf(w, "  DNS entry %s (%s, zone %s): %s\n", d.Entry, d.Provider, d.Zone, d.Text)
			for _, c := range d.Records {
				if c.Action != "matches" {
					fmt.Fprintf(w, "    %s\n", dnsChangeLine(c))
				}
			}
			if d.State == dnsWaiting {
				for _, n := range d.Notes {
					fmt.Fprintf(w, "    not written: %s\n", n)
				}
			}
		}
		var next strings.Builder
		printStackNext(&next, s.Stack, s.Open)
		for _, line := range strings.Split(strings.TrimSuffix(next.String(), "\n"), "\n") {
			if line != "" {
				fmt.Fprintf(w, "  %s\n", line)
			}
		}
	}
}

// healthJobLines are what the target's health job last wrote of a stack,
// as the project page's Health tab says it under its own reading, and the
// update it found ready in the stack's signed feed: nil when the stack
// could not be located or the bucket read, and no update line when there
// is none or the reading is stale.
func healthJobLines(ctx context.Context, file string, at *stackPlace, now time.Time) (job, update *pageState) {
	if at == nil || !onContainerService(at.Platform) {
		return nil, nil
	}
	m, err := manifest.Load(file)
	if err != nil {
		return nil, nil
	}
	r, err := readHealthRecord(ctx, m, *at)
	switch {
	case err != nil:
		return &pageState{"idle", "What the health job last wrote could not be read: " + firstLine(err.Error())}, nil
	case r == nil:
		return &pageState{"idle", sentence(noReadingWords(at.Target))}, nil
	}
	age, stale := healthAge(r, now)
	if !stale && r.Refused == "" {
		switch {
		case r.Update != nil:
			update = &pageState{"idle", r.Update.words()}
		case r.UpdateProblem != "":
			update = &pageState{"warn", updateProblemWords(r.UpdateProblem)}
		}
	}
	// The words are `differently status`'s: what the job said, then when.
	text := fmt.Sprintf("%s Read by the health job %s ago.", sentence(healthWords(*r)), durationWords(age))
	switch {
	case stale:
		return &pageState{"warn", sentence(staleWords(age, *r, m.Installation, *at))}, nil
	case r.Refused != "":
		return &pageState{"bad", sentence(healthWords(*r))}, nil
	case recordState(*r) == "healthy" || recordState(*r) == "none":
		return &pageState{"good", text}, update
	}
	return &pageState{"warn", text}, update
}
