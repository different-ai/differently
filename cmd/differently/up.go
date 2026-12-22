package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/store/lockfile"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

// differently up takes a person from an installed CLI to a server that keeps
// its records and a first sandbox that has run a command. It makes one of
// the two smallest setups the guides describe, in ~/.differently/up:
//
//	provider  one differently-server and a pool at Freestyle or Daytona
//	docker    the Compose stack for one Docker host
//
// Run again, it starts what is stopped, finishes what was interrupted and
// reports the rest. It never replaces a config, a key or a record.

// upOptions are the answers given as flags.
type upOptions struct {
	where, code, provider, credential string
	port                              int
	yes, acceptCost, json             bool
}

// upAnswer is what up, up status and up stop say with -o json.
type upAnswer struct {
	agentOutcome
	// State is none, planned, running, stopped or foreign.
	State   string  `json:"state"`
	Setup   string  `json:"setup,omitempty"`
	Plan    *upPlan `json:"plan,omitempty"`
	URL     string  `json:"url,omitempty"`
	Project string  `json:"project,omitempty"`
	Folder  string  `json:"folder"`
	// KeyCommand prints the operator key. The key itself is never here.
	KeyCommand string `json:"keyCommand,omitempty"`
	// Isolation is what a sandbox gets in the setup that is here.
	Isolation    string          `json:"isolation,omitempty"`
	Pools        []upPool        `json:"pools,omitempty"`
	FirstSandbox *upFirstSandbox `json:"firstSandbox,omitempty"`
	Sandboxes    []string        `json:"sandboxes,omitempty"`
	// TookSeconds is from the person's yes to the end.
	TookSeconds float64 `json:"tookSeconds,omitempty"`
}

type upPool struct {
	Name   string `json:"name"`
	Trust  string `json:"trust"`
	Health string `json:"health"`
}

type upFirstSandbox struct {
	Command string `json:"command"`
	Output  string `json:"output"`
	Deleted bool   `json:"deleted"`
}

// upPlan is what up would make, before it makes it.
type upPlan struct {
	Setup     string   `json:"setup"`
	Provider  string   `json:"provider,omitempty"`
	Why       string   `json:"why"`
	Isolation string   `json:"isolation"`
	Creates   []string `json:"creates"`
	// Internet is set for sandboxes whose network up blocks.
	Internet string `json:"internet,omitempty"`
	Cost     string `json:"cost"`
	URL      string `json:"url"`
	port     string
	ref      config.CredentialRef
	docker   upState
}

// upError is a failure with the code a script reads and what to run next.
type upError struct {
	reason agentReason
	next   []string
	exit   int
}

func (e *upError) Error() string { return e.reason.Text }

func upFail(code, text string, next ...string) error {
	return &upError{reason: agentReason{Code: code, Text: text}, next: next, exit: exitFailed}
}

// upNeedsPerson stops before changing anything, because a person has not
// said something only they can say.
func upNeedsPerson(code, text string, next ...string) error {
	return &upError{reason: agentReason{Code: code, Text: text}, next: next, exit: exitNotApplied}
}

func upCmd() *cobra.Command {
	var o upOptions
	cmd := &cobra.Command{
		Use:   "up",
		Short: "Set up a server that keeps its records, and run a first sandbox on it",
		Long: `Up makes the smallest setup that fits, starts it, and runs a command in a
first sandbox. It asks two things: may your code run at a provider, and do
you trust the code. Then it shows what it will create, where, and what may
cost money, and goes ahead when you say yes.

  At a provider     One differently-server on this machine, in the background,
                    and sandboxes at Freestyle or Daytona. The provider's key
                    is read from FREESTYLE_API_KEY or DAYTONA_API_KEY, or from
                    what --credential names. Up writes down where the key is,
                    never the key.
  On this machine   The Docker host stack: Differently and OpenSandbox in
                    containers. For code you trust, a sandbox is a plain
                    container that shares this machine's kernel and can reach
                    the other sandboxes, so this suits one team. For code you
                    do not trust, every sandbox runs under gVisor and is cut
                    off from the network. That needs a Linux host whose Docker
                    has gVisor's runtime, runsc. Without it up refuses, and
                    says how to install it.

Neither has a database to run. The server listens on 127.0.0.1 only. Its
config, keys and records are in ~/.differently/up, readable by you alone.

Run it again at any time. It starts what is stopped, finishes what was
interrupted, and never replaces a config, a key or a record.

Without a terminal, or with --json, it asks nothing. Give the answers as
flags, and --yes to go ahead: without --yes it prints the plan, changes
nothing and exits 3. A provider bills you for the first sandbox, so with
--yes it runs there only with --accept-cost.`,
		Example: `  differently up
  differently up --where provider --code untrusted --yes --accept-cost --json
  differently up --provider daytona --code trusted --credential file:/path/to/key
  differently up --where here --code trusted --yes
  differently up --where here --code untrusted --yes`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runUp(cmd, o) },
	}
	f := cmd.Flags()
	f.StringVar(&o.where, "where", "", "where sandboxes may run: provider or here (this machine)")
	f.StringVar(&o.code, "code", "", "trusted or untrusted; code an AI wrote or a customer sent is untrusted")
	f.StringVar(&o.provider, "provider", "", "freestyle or daytona (default: the one that fits; implies --where provider)")
	f.StringVar(&o.credential, "credential", "", "where the provider's key is: env:NAME or file:/path (default env:FREESTYLE_API_KEY or env:DAYTONA_API_KEY)")
	f.IntVar(&o.port, "port", 0, "port on 127.0.0.1 (default: 8080, or the next free one)")
	f.BoolVarP(&o.yes, "yes", "y", false, "go ahead without asking")
	f.BoolVar(&o.acceptCost, "accept-cost", false, "run the first sandbox at the provider, which bills you for it")
	cmd.PersistentFlags().BoolVar(&o.json, "json", false, "the same as -o json")

	status := &cobra.Command{
		Use: "status", Short: "Say what up set up and whether it is running", Args: cobra.NoArgs,
		Long: `Status reads what differently up made and asks its server how it is. It
changes nothing. It exits 1 when there is no setup or it is not running.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return upCommand(cmd, o.json, func(ctx context.Context, a *upAnswer) error { return upStatus(ctx, cmd.OutOrStdout(), theUpDir(), a) })
		},
	}
	var deleteData, yes bool
	stop := &cobra.Command{
		Use: "stop", Short: "Stop what up started, and keep its records", Args: cobra.NoArgs,
		Long: `Stop stops the server, or the Docker stack, that differently up started. The
config, the keys and the records stay, and differently up starts it again.
Sandboxes are not deleted: they run until their lifetime ends.

With --delete-data it also deletes the config, the keys and the records.
That cannot be undone, so it asks first, or needs --yes. It refuses while
sandboxes exist, because without the records nothing here could find them.
The network rules of a gVisor setup stay until the machine restarts; stop
prints the commands that remove them, which need root.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return upCommand(cmd, o.json, func(ctx context.Context, a *upAnswer) error {
				return upStop(ctx, cmd, theUpDir(), a, deleteData, yes)
			})
		},
	}
	stop.Flags().BoolVar(&deleteData, "delete-data", false, "also delete the config, the keys and the records")
	stop.Flags().BoolVarP(&yes, "yes", "y", false, "delete without asking")
	cmd.AddCommand(status, stop)
	return cmd
}

// upCommand runs one of the three commands and prints its answer once.
func upCommand(cmd *cobra.Command, asJSON bool, run func(context.Context, *upAnswer) error) error {
	if asJSON {
		flagOutput = "json"
	}
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	c, cancel := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	a := &upAnswer{State: "none", Folder: string(theUpDir())}
	err := run(c, a)
	if err != nil && c.Err() != nil {
		err = upFail("interrupted", "interrupted; what was made so far is kept", "differently up")
	}
	exit := exitOK
	var e *upError
	switch {
	case errors.As(err, &e):
		exit = e.exit
		a.Reasons, a.Next = append(a.Reasons, e.reason), e.next
	case err != nil:
		exit = exitFailed
		a.Reasons = append(a.Reasons, agentReason{Code: "failed", Text: err.Error()})
	}
	a.agentOutcome = agentOutcome{Exit: exit, Reasons: a.Reasons, Next: a.Next}.normal()
	if flagOutput == "json" {
		if werr := writeJSON(cmd.OutOrStdout(), a); werr != nil {
			return werr
		}
	} else if e != nil && len(e.next) > 0 {
		// main prints the error, so what to run next goes with it.
		err = fmt.Errorf("%w\nnext: %s", err, strings.Join(e.next, "\nnext: "))
	}
	if err == nil {
		return nil
	}
	return &exitError{code: exit, err: err}
}

// upTerminal says whether there is a person to ask.
var upTerminal = func(cmd *cobra.Command) bool {
	in, ok := cmd.InOrStdin().(*os.File)
	return ok && term.IsTerminal(int(in.Fd()))
}

// upAsker asks a person, or nobody.
type upAsker struct {
	connectPrompt
	person bool
}

func newUpAsker(cmd *cobra.Command) upAsker {
	return upAsker{connectPrompt{bufio.NewReader(cmd.InOrStdin()), cmd.ErrOrStderr()}, flagOutput != "json" && upTerminal(cmd)}
}

// yesNo asks until the answer is one of the two. Nothing is assumed.
func (p upAsker) yesNo(ctx context.Context, question string) (bool, error) {
	for {
		answer, err := p.ask(ctx, question+" [y/n] ")
		if err != nil {
			return false, upNeedsPerson("needs-answer", "stopped without an answer; nothing was changed", "differently up")
		}
		switch strings.ToLower(answer) {
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
	}
}

func runUp(cmd *cobra.Command, o upOptions) error {
	return upCommand(cmd, o.json, func(ctx context.Context, a *upAnswer) error {
		d, ask, progress := theUpDir(), newUpAsker(cmd), cmd.ErrOrStderr()
		if err := checkUpFlags(&o); err != nil {
			return err
		}
		s, err := d.load()
		if err != nil {
			return err
		}
		if s != nil {
			if err := sameSetup(ctx, d, s, o); err != nil {
				a.Setup = s.Setup
				return err
			}
		} else {
			plan, err := planUp(ctx, d, &o, ask)
			if err != nil {
				return err
			}
			a.State, a.Setup, a.Plan = "planned", plan.Setup, plan
			if flagOutput != "json" {
				printUpPlan(progress, plan, d)
			}
			switch {
			case o.yes:
			case ask.person:
				yes, err := ask.yesNo(ctx, "\nGo ahead?")
				if err != nil {
					return err
				}
				if !yes {
					return upNeedsPerson("needs-yes", "nothing was changed")
				}
				// The plan the person said yes to names the first sandbox
				// and who bills for it.
				o.acceptCost = true
			default:
				return upNeedsPerson("needs-yes", "nothing was changed: up goes ahead with --yes", upAgain(o, plan, "--yes"))
			}
		}
		began := time.Now()
		if err := os.MkdirAll(string(d), 0o700); err != nil {
			return err
		}
		if err := os.Chmod(string(d), 0o700); err != nil {
			return err
		}
		lock, err := lockfile.Acquire(d.path(upLockFile))
		if errors.Is(err, lockfile.ErrLocked) {
			return upFail("already-running", "another differently up is at work here", "differently up status")
		}
		if err != nil {
			return err
		}
		defer lock.Close()
		if s == nil {
			if s, err = makeUp(ctx, d, a.Plan); err != nil {
				return err
			}
		}
		if err := bringUp(ctx, d, s, a, o, ask, progress); err != nil {
			return err
		}
		a.TookSeconds = float64(time.Since(began).Milliseconds()) / 1000
		if flagOutput != "json" {
			printUp(cmd.OutOrStdout(), d, s, a)
		}
		return nil
	})
}

func checkUpFlags(o *upOptions) error {
	bad := func(text string) error { return upFail("bad-flag", text) }
	if o.provider != "" {
		if _, ok := upProviders[o.provider]; !ok {
			return bad("--provider takes freestyle or daytona")
		}
		if o.where == "here" {
			return bad("--provider and --where here say two different things")
		}
		o.where = "provider"
	}
	if o.where != "" && o.where != "provider" && o.where != "here" {
		return bad("--where takes provider or here")
	}
	if o.code != "" && o.code != "trusted" && o.code != "untrusted" {
		return bad("--code takes trusted or untrusted")
	}
	if o.port < 0 || o.port > 65535 {
		return bad("--port takes a number from 1 to 65535")
	}
	return nil
}

// sameSetup refuses answers that ask for another setup than the one that is
// here. up has one, and changing it is an edit or a new start.
func sameSetup(ctx context.Context, d upDir, s *upState, o upOptions) error {
	have := "sandboxes on this machine's Docker"
	where := "here"
	apart := s.gvisor()
	if apart {
		have += ", under gVisor"
	}
	if s.Setup == upProvider {
		have, where = "sandboxes at "+upProviders[s.Provider].title, "provider"
		apart = upProviders[s.Provider].ownKernel
	}
	if o.code == "untrusted" && !apart {
		with, next := "Freestyle", "differently up --provider freestyle --code untrusted"
		if s.Setup == upDocker {
			if _, ok := dockerHasOwnKernel(ctx, s); ok {
				with, next = "gVisor", "differently up --where here --code untrusted"
			}
		}
		return upFail("not-isolated", fmt.Sprintf("the setup in %s runs %s, in plain containers. They are not a boundary for code you do not trust, and up does not switch a setup, because sandboxes keep the runtime they were created with. To start over with %s, delete its sandboxes, then stop it and delete its records", d, have, with),
			"differently up stop --delete-data", next)
	}
	if (o.where != "" && o.where != where) || (o.provider != "" && o.provider != s.Provider) || o.credential != "" || o.port != 0 {
		file := d.path(upConfigFile)
		if s.Setup == upDocker {
			file = d.path(upEnvFile)
		}
		return upFail("setup-exists", fmt.Sprintf("there is a setup in %s already, with %s. up does not change it: edit %s, or stop it and delete its records to start over", d, have, file),
			"differently up status", "differently up stop --delete-data")
	}
	return nil
}

// planUp gets the two answers, picks the smallest setup that fits and checks
// that it can be made. It changes nothing.
func planUp(ctx context.Context, d upDir, o *upOptions, ask upAsker) (*upPlan, error) {
	if found := d.leftovers(); len(found) > 0 {
		return nil, upFail("setup-incomplete", fmt.Sprintf("%s holds %s but not %s, so up cannot tell what they belong to. Move them away, or put %s back", d, strings.Join(found, ", "), upStateFile, upStateFile))
	}
	if o.where == "" {
		if !ask.person {
			return nil, needAnswers(*o)
		}
		yes, err := ask.yesNo(ctx, "May your code and its data run in a provider's cloud?")
		if err != nil {
			return nil, err
		}
		o.where = map[bool]string{true: "provider", false: "here"}[yes]
	}
	if o.code == "" {
		if !ask.person {
			return nil, needAnswers(*o)
		}
		yes, err := ask.yesNo(ctx, "Do you trust the code? Code an AI wrote or a customer sent is not trusted.")
		if err != nil {
			return nil, err
		}
		o.code = map[bool]string{true: "trusted", false: "untrusted"}[yes]
	}
	p := &upPlan{}
	if o.where == "here" {
		if o.credential != "" {
			return nil, upFail("bad-flag", "--credential is for a provider")
		}
		p.Setup, p.docker.Setup = upDocker, upDocker
		p.Cost = "nothing: it all runs on this machine"
		again := upAgain(*o, p)
		if o.code == "untrusted" {
			p.docker.Isolation, p.Isolation = upGVisor, upGVisorIsolation("")
			p.Why = "the code stays on this machine, and you do not trust it, so gVisor and network rules keep it apart"
			if err := planGVisor(ctx, &p.docker, again); err != nil {
				return nil, err
			}
		} else {
			p.Isolation = upPlainIsolation
			p.Why = "the code stays on this machine, and you trust it"
			if err := checkDocker(ctx, &p.docker, again); err != nil {
				return nil, err
			}
		}
		if err := checkNoOtherStack(ctx, &p.docker); err != nil {
			return nil, err
		}
	} else if err := planProvider(d, o, p); err != nil {
		return nil, err
	}
	port, err := upPort(o.port)
	if err != nil {
		return nil, err
	}
	p.port, p.URL = port, localAPI("", port)
	if p.Setup == upProvider {
		p.Creates = []string{
			"one differently-server in the background on this machine, at " + p.URL + ". It runs until you stop it or the machine restarts",
			"its config, keys and records in " + string(d),
			"one sandbox at " + upProviders[p.Provider].title + ", which runs echo hello and is deleted",
		}
	} else {
		size := "about 1 GB"
		if p.docker.gvisor() {
			size = "about 1.5 GB"
		}
		p.Creates = []string{
			"two containers on this machine's Docker, Differently and OpenSandbox, at " + p.URL + ". They start again with Docker. OpenSandbox holds the Docker socket, so it controls this Docker",
			size + " of images, the first time",
			"its Compose file and keys in " + string(d) + ", and its records in the Docker volume " + upComposeProject + "_differently-data",
			"one sandbox, which runs echo hello and is deleted",
		}
		if p.docker.gvisor() {
			p.Creates = slices.Insert(p.Creates, 1,
				"a third container that keeps the network rules in place, as the nftables tables "+strings.Join(upFirewallTables, " and ")+" on this machine. The rules match the sandboxes' network only, and stay until you remove them or the machine restarts",
				"a check at each start, which runs as a sandbox would. No sandbox can be made unless it finds itself under gVisor and blocked")
			p.Internet = "off. To let every sandbox reach public addresses, add SANDBOX_INTERNET_DNS=1.1.1.1, or another public resolver, to " + d.path(upEnvFile) + " afterwards, then run differently up stop and differently up. Their images must then run as root"
		}
	}
	return p, nil
}

// planProvider picks the provider and finds its key.
func planProvider(d upDir, o *upOptions, p *upPlan) error {
	untrusted := o.code == "untrusted"
	p.Setup, p.Provider = upProvider, o.provider
	p.Why = "the code may run at a provider, and this needs one process and that provider's key"
	if p.Provider == "" {
		p.Provider = "freestyle"
		if !untrusted && o.credential == "" && os.Getenv(upProviders["freestyle"].keyEnv) == "" && os.Getenv(upProviders["daytona"].keyEnv) != "" {
			p.Provider = "daytona"
		}
	}
	info := upProviders[p.Provider]
	if untrusted {
		if !info.ownKernel {
			return upFail("not-isolated", "with "+info.title+" up would give each sandbox a container. That is not a boundary for code you do not trust; Freestyle gives each one a microVM",
				"differently up --provider freestyle --code untrusted")
		}
		p.Why = "you do not trust the code, so each sandbox gets a kernel of its own"
	}
	p.Isolation = info.isolation
	p.Cost = info.title + " bills your account for every sandbox while it exists, the first one included: " + info.size
	raw := o.credential
	if raw == "" {
		raw = "env:" + info.keyEnv
	}
	ref, err := parseUpCredential(raw, d)
	if err != nil {
		return upFail("bad-flag", err.Error())
	}
	if key, err := ref.Resolve(); err != nil || key == "" {
		again := *o
		again.provider = p.Provider
		return upFail("no-provider-key", fmt.Sprintf("no %s key at %s. Make one at %s, then set %s, or save it in a file only you can read and add --credential file:/path. up asks nothing twice: run the next command", info.title, ref, info.keyPage, info.keyEnv), upAgain(again, p))
	}
	p.ref = ref
	return nil
}

func needAnswers(o upOptions) error {
	var missing []string
	if o.where == "" {
		missing = append(missing, "--where provider or --where here (may the code and its data run in a provider's cloud?)")
	}
	if o.code == "" {
		missing = append(missing, "--code trusted or --code untrusted (code an AI wrote or a customer sent is untrusted)")
	}
	return upNeedsPerson("needs-answer", "nothing was changed: up needs "+strings.Join(missing, ", and "))
}

// upAgain is the command that gives the same answers again.
func upAgain(o upOptions, p *upPlan, more ...string) string {
	args := []string{"up"}
	if p.Setup == upProvider {
		args = append(args, "--provider", p.Provider)
	} else {
		args = append(args, "--where", "here")
	}
	args = append(args, "--code", o.code)
	if o.credential != "" {
		args = append(args, "--credential", o.credential)
	}
	if o.port != 0 {
		args = append(args, "--port", strconv.Itoa(o.port))
	}
	return commandLine(append(args, more...)...)
}

// upFirstPort is the port up tries first when none is asked for.
var upFirstPort = 8080

// upPort is the port asked for, or 8080 or the next free one after it.
func upPort(asked int) (string, error) {
	free := func(port int) bool {
		ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			return false
		}
		ln.Close()
		// A program on every interface can share the port with one on
		// 127.0.0.1, which would then answer in its place.
		return !listening(net.JoinHostPort("localhost", strconv.Itoa(port)))
	}
	if asked != 0 {
		if !free(asked) {
			return "", upFail("port-in-use", fmt.Sprintf("something else uses port %d on this machine; choose another --port, or leave it out for a free one", asked))
		}
		return strconv.Itoa(asked), nil
	}
	for port := upFirstPort; port < upFirstPort+20; port++ {
		if free(port) {
			return strconv.Itoa(port), nil
		}
	}
	return "", upFail("port-in-use", fmt.Sprintf("ports %d to %d are in use on this machine; name a free one with --port", upFirstPort, upFirstPort+19))
}

// makeUp writes the setup's files. up.json goes first, so that a run cut
// short here is resumed rather than mistaken for something else.
func makeUp(ctx context.Context, d upDir, p *upPlan) (*upState, error) {
	if s, err := d.load(); err != nil || s != nil {
		if err == nil {
			err = upFail("setup-exists", "another differently up made a setup here meanwhile", "differently up status")
		}
		return nil, err
	}
	s := &upState{Setup: p.Setup, Provider: p.Provider, DockerContext: p.docker.DockerContext, DockerHost: p.docker.DockerHost, Isolation: p.docker.Isolation}
	var err error
	if p.Setup == upProvider {
		err = writeProviderSetup(d, p.Provider, net.JoinHostPort("127.0.0.1", p.port), p.ref)
	} else {
		err = writeDockerSetup(ctx, d, s, p.port)
	}
	if err != nil {
		return nil, err
	}
	return s, d.save(s)
}

// bringUp takes a setup from wherever it is to running with a project and a
// first sandbox done, skipping what is done already.
func bringUp(ctx context.Context, d upDir, s *upState, a *upAnswer, o upOptions, ask upAsker, progress io.Writer) error {
	address, key, err := d.server(s)
	if err != nil {
		return err
	}
	a.Setup, a.URL, a.KeyCommand = s.Setup, address, d.keyCommand(s)
	found := probeUp(ctx, address, key)
	if a.State = found; found == upForeign {
		a.State = upStopped
	}
	if err := d.isolationKept(s); err != nil {
		return err
	}
	started := false
	switch found {
	case upRunning:
	case upForeign:
		if p := upProcess(d, s); s.Setup != upProvider || p == nil {
			a.State = upForeign
			return foreignServer(d, s, address)
		}
		return upFail("server-no-answer", fmt.Sprintf("the server up started runs but does not answer at %s; its log is %s", address, d.path(upLogFile)), "differently up stop", "differently up")
	default:
		started = true
		if s.Setup == upProvider {
			fmt.Fprintf(progress, "Starting differently-server at %s\n", address)
			err = startUpServer(ctx, d, s)
		} else {
			fmt.Fprintf(progress, "Starting the Docker stack at %s\n", address)
			err = startUpDocker(ctx, d, s, progress)
		}
		if err != nil {
			return err
		}
	}
	a.State = upRunning
	cl := client.New(address, key)
	if err := waitUpPools(ctx, cl, s, a, s.FirstSandboxAt != nil); err != nil {
		// A server holds the key it was started with. Stopped, the next up
		// starts it with the corrected one.
		if started && s.Setup == upProvider && s.FirstSandboxAt == nil {
			stopping, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if stopUpServer(stopping, d, s) == nil {
				a.State = upStopped
			}
		}
		return err
	}
	if a.Project, err = upProject(ctx, cl, d, s); err != nil {
		return err
	}
	if s.FirstSandboxAt == nil {
		if err := upFirst(ctx, cl, d, s, a, o, ask, progress); err != nil {
			return err
		}
	}
	why, err := rememberUp(address, key, a.Project)
	if err != nil {
		why = err.Error()
	}
	if why != "" {
		a.Reasons = append(a.Reasons, agentReason{Code: "cli-not-switched", Text: why + ", so up left that alone. Use this server with DIFFERENTLY_URL, DIFFERENTLY_API_KEY and DIFFERENTLY_PROJECT"})
	}
	if len(a.Next) == 0 {
		a.Next = []string{"differently run -- echo hello"}
		if why != "" {
			a.Next = []string{fmt.Sprintf(`DIFFERENTLY_URL=%s DIFFERENTLY_API_KEY="$(%s)" DIFFERENTLY_PROJECT=%s differently run -- echo hello`, address, a.KeyCommand, a.Project)}
		}
	}
	return nil
}

func foreignServer(d upDir, s *upState, address string) error {
	file := d.path(upConfigFile) + " (listen)"
	if s.Setup == upDocker {
		file = d.path(upEnvFile) + " (DIFFERENTLY_PORT)"
	}
	return upFail("port-in-use", fmt.Sprintf("something else answers at %s and does not take this setup's operator key. Stop it, or change the port in %s", address, file), "differently up")
}

// upPoolWait is how long the pool has to report healthy.
var upPoolWait = 45 * time.Second

// waitUpPools waits until a pool is healthy. With known, a setup whose first
// sandbox has run is reported as it is, without waiting for a slow provider.
func waitUpPools(ctx context.Context, cl *client.Client, s *upState, a *upAnswer, known bool) error {
	switch {
	case s.Setup == upProvider:
		a.Isolation = upProviders[s.Provider].isolation
	case !s.gvisor(): // else the pool says, below
		a.Isolation = upPlainIsolation
	}
	deadline := time.Now().Add(upPoolWait)
	if known {
		deadline = time.Now().Add(5 * time.Second)
	}
	for {
		var list api.List[api.Pool]
		err := cl.Do(ctx, http.MethodGet, "/v1/admin/pools", nil, &list)
		a.Pools = nil
		healthy, detail, failed := false, "", ""
		for _, p := range list.Items {
			state := "unknown"
			if p.Health != nil {
				state = p.Health.Status
				if state != "healthy" && p.Health.Message != "" {
					failed, detail = p.Name, p.Health.Message
				}
			}
			ok := state == "healthy"
			if s.gvisor() {
				// The running server says what its sandboxes get: .env may
				// have been edited since it started.
				if slices.Contains(p.Capabilities, adapter.FeatureGVisor) {
					a.Isolation = upGVisorIsolation(p.Config["dns"])
				} else if ok {
					ok, failed, detail = false, p.Name, "it does not offer "+adapter.FeatureGVisor+", and up made this setup for code you do not trust"
				}
			}
			healthy = healthy || ok
			a.Pools = append(a.Pools, upPool{Name: p.Name, Trust: p.Trust, Health: state})
		}
		if healthy {
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return err
			}
			text := "no pool is healthy"
			if failed != "" {
				text = fmt.Sprintf("pool %s is not healthy: %s", failed, detail)
				if s.Setup == upProvider {
					text += ". At a provider, the usual cause is a key it does not accept"
				}
			}
			return upFail("pool-not-healthy", text+". Correct it, then stop and start again", "differently up stop", "differently up")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// upProject is the project sandboxes are made in: the one up made, while it
// exists, else the only one, else a new one.
func upProject(ctx context.Context, cl *client.Client, d upDir, s *upState) (string, error) {
	id, visible, err := loginProject(ctx, cl, whoami{Operator: true}, "", s.Project)
	if err != nil {
		return "", err
	}
	if id == "" && len(visible) > 0 {
		id = visible[0].ID
	}
	if id == "" {
		var made struct {
			Project *api.Project `json:"project"`
		}
		if err := cl.Do(ctx, http.MethodPost, "/v1/admin/organizations", map[string]string{"name": "default", "defaultProject": "default"}, &made); err != nil {
			return "", err
		}
		if made.Project == nil {
			return "", errors.New("the server made an organization without a project")
		}
		id = made.Project.ID
	}
	if id == s.Project {
		return id, nil
	}
	s.Project = id
	return id, d.save(s)
}

// upFirst runs a command in a first sandbox and deletes the sandbox. At a
// provider it costs money, so it needs a yes of its own.
func upFirst(ctx context.Context, cl *client.Client, d upDir, s *upState, a *upAnswer, o upOptions, ask upAsker, progress io.Writer) error {
	if s.Setup == upProvider && !o.acceptCost {
		title := upProviders[s.Provider].title
		yes := false
		if ask.person && !o.yes {
			var err error
			if yes, err = ask.yesNo(ctx, "Run a first sandbox now? "+title+" bills your account for it."); err != nil {
				return err
			}
		}
		if !yes {
			a.Reasons = append(a.Reasons, agentReason{Code: "first-sandbox-not-run", Text: "no sandbox has run yet: " + title + " bills for it, so it needs your yes"})
			a.Next = []string{"differently up --accept-cost"}
			return nil
		}
	}
	fmt.Fprintln(progress, "Running echo hello in a first sandbox")
	again := []string{"differently up"}
	if s.Setup == upProvider {
		again = []string{"differently up --accept-cost"}
	}
	var out, errOut bytes.Buffer
	req := api.CreateSandboxRequest{ProjectID: a.Project, TTLSeconds: 600}
	if s.gvisor() {
		// Refused, rather than placed on a pool of plain containers.
		req.Capabilities = []string{adapter.FeatureGVisor}
	}
	code, err := runOnce(ctx, cl, req, api.ExecRequest{Args: []string{"echo", "hello"}}, false, &out, io.MultiWriter(&errOut, progress))
	cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	deleted := waitTerminated(cleanup, cl)
	if err == nil && (code != 0 || strings.TrimSpace(out.String()) != "hello") {
		err = fmt.Errorf("echo hello exited with %d and printed %q %q", code, out.String(), errOut.String())
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return upFail("first-sandbox-failed", "the server runs, but the first sandbox did not work: "+err.Error(), again...)
	}
	a.FirstSandbox = &upFirstSandbox{Command: "echo hello", Output: strings.TrimSpace(out.String()), Deleted: deleted}
	if !deleted {
		a.Reasons = append(a.Reasons, agentReason{Code: "sandbox-not-deleted-yet", Text: "the first sandbox is still being deleted; the server keeps trying while it runs"})
	}
	now := time.Now().UTC()
	s.FirstSandboxAt = &now
	return d.save(s)
}

// liveSandboxes are the sandboxes that exist in some form.
func liveSandboxes(ctx context.Context, cl *client.Client) (ids []string, terminating int, err error) {
	q := url.Values{"limit": {"200"}, "status": {"queued,provisioning,running,stopped,pausing,paused,terminating"}}
	list, err := cl.ListSandboxes(ctx, q)
	for _, sb := range list.Items {
		if sb.Status.Terminal() {
			continue
		}
		ids = append(ids, sb.ID)
		if sb.Status == api.StatusTerminating {
			terminating++
		}
	}
	return ids, terminating, err
}

// waitTerminated waits until every sandbox that is being deleted is gone:
// a server stopped before that would leave one behind.
func waitTerminated(ctx context.Context, cl *client.Client) bool {
	for {
		_, terminating, err := liveSandboxes(ctx, cl)
		if err == nil && terminating == 0 {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func upStatus(ctx context.Context, out io.Writer, d upDir, a *upAnswer) error {
	s, err := d.load()
	if err != nil {
		return err
	}
	if s == nil {
		return upFail("no-setup", "differently up has made nothing on this machine", "differently up")
	}
	address, key, err := d.server(s)
	if err != nil {
		return err
	}
	a.Setup, a.URL, a.Project, a.KeyCommand = s.Setup, address, s.Project, d.keyCommand(s)
	switch a.State = probeUp(ctx, address, key); a.State {
	case upStopped:
		return upFail("stopped", fmt.Sprintf("the setup in %s is stopped. Its records are kept", d), "differently up")
	case upForeign:
		return foreignServer(d, s, address)
	}
	cl := client.New(address, key)
	if err := waitUpPools(ctx, cl, s, a, true); err != nil {
		return err
	}
	var changed *upError
	if errors.As(d.isolationKept(s), &changed) {
		a.Reasons = append(a.Reasons, changed.reason)
	}
	if a.Sandboxes, _, err = liveSandboxes(ctx, cl); err != nil {
		return err
	}
	if s.FirstSandboxAt == nil {
		a.Reasons = append(a.Reasons, agentReason{Code: "first-sandbox-not-run", Text: "no sandbox has run yet"})
		a.Next = []string{"differently up"}
	}
	if flagOutput != "json" {
		printUpStatus(out, d, s, a)
	}
	return nil
}

func upStop(ctx context.Context, cmd *cobra.Command, d upDir, a *upAnswer, deleteData, yes bool) error {
	s, err := d.load()
	if err != nil {
		return err
	}
	if s == nil {
		return upFail("no-setup", "differently up has made nothing on this machine, so there is nothing to stop")
	}
	lock, err := lockfile.Acquire(d.path(upLockFile))
	if errors.Is(err, lockfile.ErrLocked) {
		return upFail("already-running", "another differently up is at work here", "differently up status")
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	a.Setup = s.Setup
	address, key, err := d.server(s)
	if err != nil {
		return err
	}
	a.URL = address
	a.State = probeUp(ctx, address, key)
	if a.State == upRunning && s.Setup == upProvider && upProcess(d, s) == nil {
		return upFail("not-started-by-up", fmt.Sprintf("the server at %s was not started by differently up; stop it where it was started", address))
	}
	live := s.LiveAtStop
	if a.State == upRunning {
		cl := client.New(address, key)
		waiting, cancel := context.WithTimeout(ctx, 30*time.Second)
		waitTerminated(waiting, cl)
		cancel()
		if live, _, err = liveSandboxes(ctx, cl); err != nil {
			return err
		}
	}
	a.Sandboxes = live
	if deleteData {
		if len(live) > 0 {
			next := append([]string{"differently up"}, commandLine(append([]string{"sandbox", "delete"}, live...)...), "differently up stop --delete-data")
			if a.State == upRunning {
				next = next[1:]
			}
			return upFail("sandboxes-exist", fmt.Sprintf("%d sandboxes exist, and without the records nothing here could find them. Nothing was changed. Delete them first", len(live)), next...)
		}
		unknown := ""
		if a.State != upRunning && s.StoppedAt == nil && s.FirstSandboxAt != nil {
			unknown = "The server ended without up stop, so sandboxes may still exist, and nothing here could find them afterwards. To check, start it again with differently up. "
			a.Reasons = append(a.Reasons, agentReason{Code: "sandboxes-unknown", Text: strings.TrimSpace(unknown)})
		}
		if !yes {
			ask := newUpAsker(cmd)
			if !ask.person {
				return upNeedsPerson("needs-yes", "nothing was changed: deleting the config, the keys and the records cannot be undone, and needs --yes", "differently up stop --delete-data --yes")
			}
			sure, err := ask.yesNo(ctx, fmt.Sprintf("%sDelete the config, the keys and the records in %s? This cannot be undone.", unknown, d))
			if err != nil {
				return err
			}
			if !sure {
				return upNeedsPerson("needs-yes", "nothing was changed")
			}
		}
	}
	if s.Setup == upProvider {
		err = stopUpServer(ctx, d, s)
	} else {
		args := []string{"stop"}
		if deleteData {
			args = []string{"down", "--volumes"}
		}
		if s.gvisor() {
			// Every container goes, even if .env no longer has the profile.
			args = append([]string{"--profile", upGVisor}, args...)
		}
		if err = upCompose(ctx, d, s, cmd.ErrOrStderr(), args...); err != nil {
			err = upFail("stack-not-stopped", "docker compose could not stop the stack: "+err.Error()+". Is Docker running?", "differently up status")
		}
	}
	if err != nil {
		return err
	}
	a.State = upStopped
	if deleteData {
		if err := forgetUp(address, key); err != nil {
			return err
		}
		left, err := d.removeAll()
		if err != nil {
			return err
		}
		a.State = "none"
		if s.gvisor() {
			a.Reasons = append(a.Reasons, agentReason{Code: "network-rules-kept", Text: "this machine keeps the network rules of the sandboxes until it restarts. They match nothing now. To remove them, as root: sudo nft delete table " + strings.Join(upFirewallTables, "; sudo nft delete table ")})
		}
		if len(left) > 0 {
			a.Reasons = append(a.Reasons, agentReason{Code: "files-kept", Text: fmt.Sprintf("%s still holds files up did not make: %s", d, strings.Join(left, ", "))})
		}
	} else {
		now := time.Now().UTC()
		s.LiveAtStop, s.StoppedAt = live, &now
		if err := d.save(s); err != nil {
			return err
		}
		a.Next = []string{"differently up"}
	}
	if len(live) > 0 {
		a.Reasons = append(a.Reasons, agentReason{Code: "sandboxes-exist", Text: fmt.Sprintf("%d sandboxes still exist. They run, and cost what they cost, until you start up again and delete them or their lifetime ends", len(live))})
	}
	if flagOutput != "json" {
		out := cmd.OutOrStdout()
		if deleteData {
			fmt.Fprintln(out, "Stopped, and its config, keys and records are deleted.")
		} else {
			fmt.Fprintf(out, "Stopped. Its config, keys and records are kept. Start it again with: differently up\n")
		}
		printUpNotes(out, a)
	}
	return nil
}

func printUpPlan(w io.Writer, p *upPlan, d upDir) {
	name := "One Docker host: Differently and OpenSandbox on this machine"
	if p.Setup == upProvider {
		name = "One server here, and sandboxes at " + upProviders[p.Provider].title
	} else if p.docker.gvisor() {
		name += ", every sandbox under gVisor"
	}
	fmt.Fprintf(w, "\n%s\n\n  Why          %s\n  A sandbox is %s\n  It creates\n", name, p.Why, p.Isolation)
	for _, c := range p.Creates {
		fmt.Fprintf(w, "    - %s\n", c)
	}
	if p.Internet != "" {
		fmt.Fprintf(w, "  Internet     %s\n", p.Internet)
	}
	if p.ref.String() != "" {
		fmt.Fprintf(w, "  Key          read from %s, and not copied\n", p.ref)
	}
	fmt.Fprintf(w, "  Cost         %s\n  You need no  database, Kubernetes or config file\n", p.Cost)
}

func printUp(w io.Writer, d upDir, s *upState, a *upAnswer) {
	fmt.Fprintf(w, "\nDifferently is running at %s (%.0f s)\n\n", a.URL, a.TookSeconds)
	if a.FirstSandbox != nil {
		gone := "It is deleted."
		if !a.FirstSandbox.Deleted {
			gone = "It is being deleted."
		}
		fmt.Fprintf(w, "  First sandbox  ran %s, which printed %q. %s\n", a.FirstSandbox.Command, a.FirstSandbox.Output, gone)
	}
	printUpFacts(w, d, s, a)
	printUpNotes(w, a)
	fmt.Fprintf(w, "\nNext:\n")
	for _, n := range append(a.Next, "differently up status", "differently up stop") {
		fmt.Fprintf(w, "  %s\n", n)
	}
	if s.Setup == upProvider {
		fmt.Fprintf(w, "\nAfter this machine restarts, start it again with: differently up\n")
	}
}

func printUpStatus(w io.Writer, d upDir, s *upState, a *upAnswer) {
	fmt.Fprintf(w, "Differently is running at %s\n\n", a.URL)
	printUpFacts(w, d, s, a)
	fmt.Fprintf(w, "  Sandboxes      %d\n", len(a.Sandboxes))
	printUpNotes(w, a)
}

func printUpFacts(w io.Writer, d upDir, s *upState, a *upAnswer) {
	for _, p := range a.Pools {
		fmt.Fprintf(w, "  Pool           %s (%s): %s\n", p.Name, p.Trust, p.Health)
	}
	records := "the Docker volume " + upComposeProject + "_differently-data"
	if s.Setup == upProvider {
		records = d.path(upDataDir)
	}
	fmt.Fprintf(w, "  A sandbox is   %s\n  Records        %s\n  Operator key   %s\n  Dashboard      %s/dashboard/\n", a.Isolation, records, a.KeyCommand, a.URL)
}

func printUpNotes(w io.Writer, a *upAnswer) {
	for _, r := range a.Reasons {
		fmt.Fprintf(w, "  Note           %s\n", r.Text)
	}
}
