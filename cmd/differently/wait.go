package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
)

// differently wait blocks until a condition holds or a timeout passes: what
// an agent or a script runs instead of a loop of sleeps and status reads,
// and what a session that may not poll can run at all. Each condition reads
// what another command already reads, the same way: a stack's health and
// release as update reads them while it watches a stack, its update record
// as update keeps it, a target's cluster as the console checks it. wait
// changes nothing.

// waitDefaults are each condition's default timeout: long enough for the
// usual case, short enough that a stuck one is noticed.
var waitDefaults = map[string]time.Duration{
	"healthy": 15 * time.Minute,
	"version": 20 * time.Minute,
	"address": 30 * time.Minute,
	"update":  30 * time.Minute,
	"cluster": 15 * time.Minute,
}

// waitGrace is how long the last reading may run past the timeout.
const waitGrace = 30 * time.Second

// waitSleep waits between readings; the tests move a clock instead.
var waitSleep = func(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// waitReading is one reading of a condition.
type waitReading struct {
	// state is a code that stays the same between releases; text is the
	// reading in words.
	state, text string
	// holds is true when the condition holds; failed when it cannot hold
	// without a person, so waiting longer would not help.
	holds, failed bool
	details       waitDetails
	// next are the commands to run after this reading.
	next []string
}

// waitDetails are what a condition read, beside its state.
type waitDetails struct {
	// Where is where the stack runs, as diff names it.
	Where string `json:"where,omitempty"`
	// Services are a stack's services and their replicas.
	Services []serviceHealth `json:"services,omitempty"`
	// Version is the stack's installed version; Release the latest
	// revision's state as Helm or the platform's record has it.
	Version string `json:"version,omitempty"`
	Release string `json:"release,omitempty"`
	// Last is the last update in the stack's update record, Checked when
	// its updater last looked, and Notes why it took no newer version.
	Last    *updateResult `json:"last,omitempty"`
	Checked *time.Time    `json:"checked,omitempty"`
	Notes   []string      `json:"notes,omitempty"`
	// HTTPStatus and Certificate are what an address answered.
	HTTPStatus  int              `json:"httpStatus,omitempty"`
	Certificate *waitCertificate `json:"certificate,omitempty"`
	// Context is a target's kubectl context.
	Context string `json:"context,omitempty"`
}

// waitCertificate is the certificate an address presented.
type waitCertificate struct {
	Subject  string    `json:"subject"`
	Names    []string  `json:"names,omitempty"`
	Issuer   string    `json:"issuer"`
	NotAfter time.Time `json:"notAfter"`
}

// waitAnswer is what wait says with -o json.
type waitAnswer struct {
	agentOutcome
	Condition      string `json:"condition"`
	Subject        string `json:"subject"`
	State          string `json:"state"`
	Text           string `json:"text"`
	WaitedSeconds  int    `json:"waitedSeconds"`
	TimeoutSeconds int    `json:"timeoutSeconds"`
	Readings       int    `json:"readings"`
	waitDetails
}

// waitSpec is one wait.
type waitSpec struct {
	// condition is the subcommand; goal says in words what is waited for:
	// "notes is healthy".
	condition, subject, goal string
	timeout, interval        time.Duration
	// progress gets a line when the reading changes, and at least once a
	// minute while it does not.
	progress io.Writer
}

// until reads the condition until it holds, cannot hold, or the timeout
// passes.
func (w waitSpec) until(ctx context.Context, read func(context.Context) waitReading) waitAnswer {
	start := timeNow()
	deadline := start.Add(w.timeout)
	// A reading that starts before the timeout may finish after it, so the
	// last one is a real reading rather than a cancelled one.
	ctx, cancel := context.WithTimeout(ctx, w.timeout+waitGrace)
	defer cancel()
	var said string
	var saidAt time.Time
	var r waitReading
	readings := 0
	answer := func(exit int, reasons []agentReason) waitAnswer {
		waited := timeNow().Sub(start)
		return waitAnswer{
			agentOutcome: agentOutcome{Exit: exit, Reasons: reasons, Next: r.next}.normal(),
			Condition:    w.condition, Subject: w.subject, State: r.state, Text: r.text,
			WaitedSeconds: int(waited.Round(time.Second) / time.Second), TimeoutSeconds: int(w.timeout / time.Second),
			Readings: readings, waitDetails: r.details,
		}
	}
	for {
		readings++
		r = read(ctx)
		switch {
		case r.holds:
			return answer(exitOK, nil)
		case r.failed:
			return answer(exitFailed, []agentReason{{Code: r.state, Text: r.text, Subject: w.subject}})
		}
		now := timeNow()
		if r.text != said || now.Sub(saidAt) >= time.Minute {
			fmt.Fprintf(w.progress, "waiting until %s (%s of %s): %s\n", w.goal,
				waitDuration(now.Sub(start)), waitDuration(w.timeout), r.text)
			said, saidAt = r.text, now
		}
		left := deadline.Sub(now)
		if left <= 0 {
			break
		}
		if err := waitSleep(ctx, min(w.interval, left)); err != nil {
			if errors.Is(err, context.Canceled) {
				return answer(exitFailed, []agentReason{{Code: "interrupted", Text: "the wait was interrupted", Subject: w.subject}})
			}
			break
		}
	}
	return answer(exitTimeout, []agentReason{
		{Code: "timeout", Text: fmt.Sprintf("waited %s until %s, and it did not happen", waitDuration(w.timeout), w.goal), Subject: w.subject},
		{Code: r.state, Text: r.text, Subject: w.subject},
	})
}

// waitDuration says a duration the way a person sets one: 15m, 1m30s.
func waitDuration(d time.Duration) string {
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

func waitCmd() *cobra.Command {
	var file string
	var timeout, interval time.Duration
	cmd := &cobra.Command{
		Use:   "wait",
		Short: "Block until a stack is healthy, runs a version, an address answers, an update finished or a cluster answers",
		Long: `Waits until a condition holds, then exits 0. It reads the condition every
--interval, prints a line to standard error when the reading changes and at
least once a minute, and stops at --timeout. Run it instead of a loop of
sleeps and status reads: it is one command that blocks.

  differently wait healthy STACK            every service of the stack is ready
  differently wait version STACK VERSION    the stack runs that version
  differently wait address ADDRESS          the address answers over HTTPS with a valid certificate
  differently wait update STACK             no update of the stack is in progress, and the last one did not fail
  differently wait cluster TARGET           the target's cluster answers kubectl

It exits 0 when the condition holds, 1 when it cannot hold without a person
(an update that failed, a target with no cluster), and 2 when the timeout
passed first: waiting again may still see it hold. The reason is the last
line on standard error. With -o json it prints one object on standard
output with ok, exit, reasons (code and text), next (commands to run),
the state and what was read. The states, which stay the same between
releases:

  healthy   healthy, not-healthy, none, in-progress, unknown
  version   deployed, other-version, in-progress, failed, none, unknown
  address   answers, certificate-invalid, server-error, no-answer, unknown
  update    finished, failed, rolled-back, not-run, in-progress, none, unknown
  cluster   answers, no-context, no-answer, no-cluster

A wait that timed out has the reason timeout first, then the last state.

Each condition reads what another command reads, the same way. A stack's
health and release are read where it runs, as differently update reads them
while it watches a stack after an update. An update record is the one
update keeps. A cluster is asked with kubectl get --raw=/readyz, as the
console checks it. wait changes nothing.

` + docsBase + `guides/agents/`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.PersistentFlags().DurationVar(&timeout, "timeout", 0, "stop waiting after this long (default: 15m for healthy and cluster, 20m for version, 30m for address and update)")
	cmd.PersistentFlags().DurationVar(&interval, "interval", 10*time.Second, "how often to read the condition")

	// run runs one condition and says how it ended.
	run := func(cmd *cobra.Command, condition, subject, goal string, read func(context.Context) waitReading) error {
		t := timeout
		if t <= 0 {
			t = waitDefaults[condition]
		}
		if interval <= 0 {
			return errors.New("--interval must be more than 0")
		}
		w := waitSpec{condition: condition, subject: subject, goal: goal, timeout: t, interval: interval, progress: cmd.ErrOrStderr()}
		a := w.until(cmd.Context(), read)
		if flagOutput == "json" {
			if err := writeJSON(cmd.OutOrStdout(), a); err != nil {
				return err
			}
		} else if a.OK {
			fmt.Fprintf(cmd.OutOrStdout(), "%s, after %s: %s\n", goal, waitDuration(time.Duration(a.WaitedSeconds)*time.Second), a.Text)
		}
		return failWith(a.agentOutcome)
	}
	// stack reads the setup file and checks it has the stack.
	stack := func(cmd *cobra.Command, name string) (*manifest.Manifest, string, error) {
		file, err := setupFilePath(cmd, "file")
		if err != nil {
			return nil, "", err
		}
		d, err := readApplyFile(file)
		if err != nil {
			return nil, "", err
		}
		if d.manifest == nil {
			return nil, "", fmt.Errorf("%s has no stack %s", file, name)
		}
		if _, ok := d.manifest.Stacks[name]; !ok {
			return nil, "", fmt.Errorf("%s has no stack %s", file, name)
		}
		return d.manifest, file, nil
	}
	addFile := func(c *cobra.Command) *cobra.Command {
		c.Flags().StringVarP(&file, "file", "f", defaultApplyFile, "the setup file (default: the installation's differently.yaml)")
		return c
	}

	healthy := addFile(&cobra.Command{
		Use: "healthy STACK", Short: "Wait until every service of a stack is ready and no install or update is in progress", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, file, err := stack(cmd, args[0])
			if err != nil {
				return err
			}
			return run(cmd, "healthy", args[0], args[0]+" is healthy", waitHealthy(m, file, args[0], fileArgs(cmd, file)))
		},
	})
	version := addFile(&cobra.Command{
		Use: "version STACK VERSION", Short: "Wait until a stack runs a version: its release deployed at it", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, file, err := stack(cmd, args[0])
			if err != nil {
				return err
			}
			if chart.IsRange(args[1]) {
				return fmt.Errorf("%s is a range: wait version waits for one version, such as 1.4.2", args[1])
			}
			return run(cmd, "version", args[0], args[0]+" runs "+strings.TrimPrefix(args[1], "v"), waitVersion(m, file, args[0], args[1], fileArgs(cmd, file)))
		},
	})
	address := &cobra.Command{
		Use: "address ADDRESS", Short: "Wait until an address answers over HTTPS with a valid certificate", Args: cobra.ExactArgs(1),
		Long: `Waits until the address answers over HTTPS with a certificate this machine
trusts for its name, and a status below 500. ADDRESS is a host name, such
as notes.acme.com, or an https:// address with a path. A redirect counts as
an answer and is not followed. While the name does not resolve, the
connection is refused, the certificate is not valid for the name (a
default or staging certificate), or the answer is a 5xx, it waits.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			u, err := waitAddressURL(args[0])
			if err != nil {
				return err
			}
			return run(cmd, "address", u.Host, u.String()+" answers over HTTPS", waitAddress(u))
		},
	}
	var since string
	update := addFile(&cobra.Command{
		Use: "update STACK", Short: "Wait until no update of a stack is in progress, and say what the last one did", Args: cobra.ExactArgs(1),
		Long: `Waits until no install or update of the stack is in progress, then reads
its update record, the one differently update and the updater keep where
the stack runs. It exits 0 when the last update recorded did not fail, and
1 when it failed or was rolled back: that version is held, and a person
decides (differently update --check says why).

With --since, only an update recorded at or after that time counts: wait
first waits for the updater to run once after it. --since takes a time,
such as 2026-12-10T09:00:00Z, or a duration before now, such as 10m.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			m, file, err := stack(cmd, args[0])
			if err != nil {
				return err
			}
			from, err := waitSince(since, timeNow())
			if err != nil {
				return err
			}
			return run(cmd, "update", args[0], "no update of "+args[0]+" is in progress", waitUpdate(m, file, args[0], from, fileArgs(cmd, file)))
		},
	})
	update.Flags().StringVar(&since, "since", "", "count only an update recorded at or after this time (RFC 3339, or a duration before now such as 10m)")
	cluster := addFile(&cobra.Command{
		Use: "cluster TARGET", Short: "Wait until a target's cluster answers kubectl", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			file, err := setupFilePath(cmd, "file")
			if err != nil {
				return err
			}
			m, err := manifest.Load(file)
			if err != nil {
				return err
			}
			// Read as cloud diff reads it, so the rules that give a
			// target a cluster are the same.
			f, _, err := loadInfra(file, io.Discard)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(f.Targets, func(t infraTarget) bool { return t.Name == args[0] })
			if i < 0 {
				return fmt.Errorf("%s has no target %s", file, args[0])
			}
			t := f.Targets[i]
			if gets, why := f.needsCluster(cmd.Context(), t); !gets {
				r := waitReading{state: "no-cluster", text: "target " + t.Name + " gets no cluster: " + why, failed: true}
				return run(cmd, "cluster", t.Name, "the cluster of target "+t.Name+" answers", func(context.Context) waitReading { return r })
			}
			return run(cmd, "cluster", t.Name, "the cluster of target "+t.Name+" answers", waitCluster(m, f, t, fileArgs(cmd, file)))
		},
	})
	cmd.AddCommand(healthy, version, address, update, cluster)
	return cmd
}

// waitHealthy reads a stack as update reads it while it watches one: its
// release, then its services, live where it runs.
func waitHealthy(m *manifest.Manifest, file, name string, files []string) func(context.Context) waitReading {
	status := commandLine(append([]string{"status", name}, files...)...)
	return func(ctx context.Context) waitReading {
		p, at, rel, r := waitLocate(ctx, m, file, name)
		if p == nil {
			return r
		}
		r.next = []string{status}
		if rel == nil {
			r.state, r.text = "none", "nothing of the stack is installed yet"
			return r
		}
		if inProgress(rel) {
			r.state, r.text = "in-progress", fmt.Sprintf("an install or update is in progress: %s", releaseWords(p, rel))
			return r
		}
		h, err := p.Health(ctx, at)
		if err != nil {
			r.state, r.text = "unknown", "its health could not be read: "+firstLine(err.Error())
			return r
		}
		hr := healthRecord{Services: h.Services}
		r.details.Services = h.Services
		r.state, r.text = recordState(hr), healthWords(hr)
		r.holds = r.state == "healthy"
		return r
	}
}

// waitVersion reads a stack's release as update reads it: the version that
// last deployed, and the latest revision's state.
func waitVersion(m *manifest.Manifest, file, name, want string, files []string) func(context.Context) waitReading {
	want = strings.TrimPrefix(want, "v")
	return func(ctx context.Context) waitReading {
		p, _, rel, r := waitLocate(ctx, m, file, name)
		if p == nil {
			return r
		}
		r.next = []string{commandLine(append([]string{"status", name}, files...)...)}
		if rel == nil {
			r.state, r.text = "none", "nothing of the stack is installed yet"
			return r
		}
		have, attempt := strings.TrimPrefix(rel.version, "v"), strings.TrimPrefix(rel.attempt, "v")
		switch {
		case inProgress(rel):
			r.state, r.text = "in-progress", fmt.Sprintf("an install or update is in progress: %s", releaseWords(p, rel))
		case rel.status == "deployed" && have == want:
			r.state, r.text, r.holds = "deployed", fmt.Sprintf("runs %s", want), true
			r.next = []string{commandLine(append([]string{"wait", "healthy", name}, files...)...)}
		case rel.status == "failed" && attempt == want:
			r.state, r.failed = "failed", true
			r.text = fmt.Sprintf("the install or update to %s failed", want)
			if have != "" {
				r.text += fmt.Sprintf(", and %s still runs", have)
			}
			r.next = append(r.next, commandLine(append([]string{"update", "--check", "--stack", name}, files...)...))
		case have == "":
			r.state, r.text = "none", fmt.Sprintf("no version has deployed yet: %s", releaseWords(p, rel))
		default:
			r.state, r.text = "other-version", fmt.Sprintf("runs %s, not %s", have, want)
		}
		return r
	}
}

// waitUpdate waits until nothing is in progress, then reads the stack's
// update record. With since, a record the updater wrote before it does not
// count.
func waitUpdate(m *manifest.Manifest, file, name string, since time.Time, files []string) func(context.Context) waitReading {
	check := commandLine(append([]string{"update", "--check", "--stack", name}, files...)...)
	return func(ctx context.Context) waitReading {
		p, at, rel, r := waitLocate(ctx, m, file, name)
		if p == nil {
			return r
		}
		r.next = []string{check}
		if rel == nil {
			r.state, r.text = "none", "nothing of the stack is installed yet: differently apply installs it, and updates follow"
			return r
		}
		if inProgress(rel) {
			r.state, r.text = "in-progress", fmt.Sprintf("an install or update is in progress: %s", releaseWords(p, rel))
			return r
		}
		rec, err := updateRecordAt(m, at)
		if err != nil {
			r.state, r.text = "unknown", firstLine(err.Error())
			return r
		}
		st, err := rec.read(ctx)
		if err != nil {
			r.state, r.text = "unknown", "its update record could not be read: "+firstLine(err.Error())
			return r
		}
		if st == nil {
			st = &updateStore{}
		}
		r.details.Checked, r.details.Notes = st.Checked, st.Notes
		last := st.Last
		if last != nil && last.At.Before(since) {
			last = nil
		}
		r.details.Last = last
		checked := st.Checked != nil && !st.Checked.Before(since)
		switch {
		case !since.IsZero() && last == nil && !checked:
			r.state = "not-run"
			r.text = fmt.Sprintf("no update or check is recorded since %s", since.UTC().Format(time.RFC3339))
			if st.Checked != nil {
				r.text += fmt.Sprintf("; the last check was at %s", st.Checked.UTC().Format(time.RFC3339))
			}
		case last != nil && (last.Result == "failed" || last.Result == "rolled-back"):
			r.state, r.text, r.failed = last.Result, last.line(), true
		case last != nil:
			r.state, r.text, r.holds = "finished", last.line(), true
			r.next = []string{commandLine(append([]string{"status", name}, files...)...)}
		default:
			r.state, r.holds = "finished", true
			r.text = fmt.Sprintf("no update is in progress, and %s runs", rel.version)
			if st.Next != "" {
				r.text += fmt.Sprintf("; %s was the newest version allowed at the last check", st.Next)
			}
		}
		return r
	}
}

// waitLocate finds where a stack runs and reads its release. With p nil,
// r is the reading that says why it could not.
func waitLocate(ctx context.Context, m *manifest.Manifest, file, name string) (stackPlatform, stackPlace, *installedRelease, waitReading) {
	var r waitReading
	p, at, err := locateStack(ctx, m, file, name)
	if err != nil {
		r.state, r.text = "unknown", "could not be located: "+firstLine(err.Error())
		return nil, at, nil, r
	}
	r.details.Where = at.Where
	rel, err := p.Installed(ctx, at, "")
	if err != nil {
		r.state, r.text = "unknown", "its release could not be read: "+firstLine(err.Error())
		return nil, at, nil, r
	}
	if rel != nil {
		r.details.Version, r.details.Release = rel.version, rel.status
	}
	return p, at, rel, r
}

// inProgress says whether an install, update, rollback or removal of the
// release has not finished.
func inProgress(rel *installedRelease) bool {
	return strings.HasPrefix(rel.status, "pending") || rel.status == "uninstalling"
}

// releaseWords say a release's state as update says it.
func releaseWords(p stackPlatform, rel *installedRelease) string {
	if onContainerService(p.Name()) {
		return fmt.Sprintf("its record on %s says it is %s", p.Name().Title(), rel.status)
	}
	return "Helm says the release is " + rel.status
}

// waitAddressURL is the address to ask: https, with the path given or /.
func waitAddressURL(raw string) (*url.URL, error) {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil, fmt.Errorf("%s is not an address: %w", raw, err)
	case u.Scheme != "https":
		return nil, fmt.Errorf("%s is not https: wait address checks the certificate, so give a host name or an https:// address", raw)
	case u.Hostname() == "":
		return nil, fmt.Errorf("%s names no host", raw)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u, nil
}

// addressClient asks an address. It checks the certificate as any HTTPS
// client on this machine does, and follows no redirect. The tests trust
// their own server's certificate.
var addressClient = func() *http.Client {
	return &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// waitAddress asks the address once per reading.
func waitAddress(u *url.URL) func(context.Context) waitReading {
	return func(ctx context.Context) waitReading {
		var r waitReading
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			r.state, r.text, r.failed = "unknown", err.Error(), true
			return r
		}
		resp, err := addressClient().Do(req)
		if err != nil {
			r.state, r.text = addressProblem(u.Hostname(), err)
			return r
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		r.details.HTTPStatus = resp.StatusCode
		if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
			c := resp.TLS.PeerCertificates[0]
			r.details.Certificate = &waitCertificate{Subject: c.Subject.CommonName, Names: c.DNSNames, Issuer: c.Issuer.CommonName, NotAfter: c.NotAfter.UTC()}
		}
		if resp.StatusCode >= 500 {
			r.state, r.text = "server-error", fmt.Sprintf("answers with HTTP %d, so what is behind it is not ready yet", resp.StatusCode)
			return r
		}
		r.state, r.holds = "answers", true
		r.text = fmt.Sprintf("answers with HTTP %d and a valid certificate", resp.StatusCode)
		if c := r.details.Certificate; c != nil {
			r.text += fmt.Sprintf(" issued by %s, valid until %s", c.Issuer, c.NotAfter.Format("2 Jan 2006"))
		}
		return r
	}
}

// addressProblem says why an address did not answer, as a state and words.
func addressProblem(host string, err error) (state, text string) {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var (
		verify   *tls.CertificateVerificationError
		hostname x509.HostnameError
		unknown  x509.UnknownAuthorityError
		invalid  x509.CertificateInvalidError
		dns      *net.DNSError
	)
	switch {
	case errors.As(err, &hostname):
		return "certificate-invalid", fmt.Sprintf("the certificate is not for %s yet (%s): the ingress may still serve its default certificate while the real one is issued", host, firstLine(hostname.Error()))
	case errors.As(err, &unknown):
		return "certificate-invalid", fmt.Sprintf("the certificate is not signed by an authority this machine trusts (%s): a staging or self-signed certificate", firstLine(unknown.Error()))
	case errors.As(err, &invalid):
		return "certificate-invalid", "the certificate is not valid: " + firstLine(invalid.Error())
	case errors.As(err, &verify):
		return "certificate-invalid", "the certificate is not valid: " + firstLine(verify.Error())
	case errors.As(err, &dns):
		return "no-answer", fmt.Sprintf("%s does not resolve yet: point its DNS record at the stack's address (differently status says whether the records match)", host)
	}
	return "no-answer", "nothing answers yet: " + firstLine(err.Error())
}

// waitCluster asks a target's cluster whether it is ready, as the console
// does: kubectl get --raw=/readyz on the target's context.
func waitCluster(m *manifest.Manifest, f infraFile, t infraTarget, files []string) func(context.Context) waitReading {
	kube := f.infraContext(t)
	return func(ctx context.Context) waitReading {
		r := waitReading{details: waitDetails{Context: kube}}
		// The same check every stack command makes before it reaches the
		// cluster: the context exists, and GKE's sign-in plugin is there.
		if _, _, err := stackKube(ctx, m, chart.Stack{Target: t.Name}); err != nil {
			r.state, r.text = "no-context", firstLine(err.Error())
			r.next = []string{commandLine(append([]string{"cloud", "diff", "--target", t.Name}, files...)...)}
			if strings.Contains(err.Error(), "gke-gcloud-auth-plugin") {
				r.failed = true
			}
			return r
		}
		if err := clusterAnswers(ctx, kube); err != nil {
			r.state, r.text = "no-answer", fmt.Sprintf("the cluster at kubectl context %s does not answer yet: %s", kube, firstLine(err.Error()))
			return r
		}
		r.state, r.holds = "answers", true
		r.text = fmt.Sprintf("the cluster answers at kubectl context %s", kube)
		r.next = []string{commandLine(append([]string{"diff"}, files...)...)}
		return r
	}
}

// clusterAnswers asks the cluster at a kubectl context whether its API
// server is ready: what the console's overview and wait cluster both ask.
func clusterAnswers(ctx context.Context, kube string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := toolRun(ctx, "kubectl", "--context", kube, "get", "--raw=/readyz")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "ok" {
		return fmt.Errorf("its API server says %q", firstLine(strings.TrimSpace(out)))
	}
	return nil
}

// waitSince is the time --since names: an RFC 3339 time, or a duration
// before now. Empty is the zero time: every record counts.
func waitSince(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("--since %s is neither a time such as 2026-12-10T09:00:00Z nor a duration such as 10m", s)
}
