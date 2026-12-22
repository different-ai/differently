package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/different-ai/differently/deploy/compose"
	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/secrets"
)

// The Docker setup: the stack of docs/deploy/docker.md, from the Compose
// file built into the CLI, on this machine's Docker.

// upComposeProject keeps the stack apart from one started by hand from the
// guide, whose project is named differently.
const upComposeProject = "differently-up"

const (
	upDockerGuide = "https://different-ai.github.io/differently/docs/deploy/docker/"
	upGVisorGuide = upDockerGuide + "#for-code-you-do-not-trust-gvisor"
)

// upGVisor is the stack for code nobody trusts: the profile that turns it on
// in the Compose file, and what up.json calls it.
const upGVisor = "gvisor"

// The Compose file gives these fixed names, so one machine has them once.
const upSandboxNetwork = "differently-sandboxes"

var upFirewallTables = []string{"inet differently_sandboxes", "bridge differently_sandboxes"}

// upLastServerWithoutGVisor refuses to start with isolation: gvisor.
const upLastServerWithoutGVisor = "0.1.0-rc.12"

// upPlainIsolation is what a sandbox gets on this machine's Docker for code
// the person trusts.
const upPlainIsolation = "a plain container that shares this machine's kernel. Code in one sandbox can run commands in another, whatever its project, and can reach this machine's own services. Use it for one team and code you trust"

// upGVisorIsolation is what a sandbox gets in a stack for code nobody trusts.
// dns is the resolver of a pool whose internet access is on.
func upGVisorIsolation(dns string) string {
	text := "a container under gVisor, whose own kernel answers the code's system calls. It is not a microVM. Network rules on this machine keep it from the other sandboxes, this machine, private networks and cloud metadata. "
	if dns == "" {
		return text + "It has no internet access"
	}
	return text + "It can reach any public internet address, and asks " + dns + " for names. Its image must run as root"
}

func (s *upState) gvisor() bool { return s.Setup == upDocker && s.Isolation == upGVisor }

// upGOOS is the system this program runs on.
var upGOOS = runtime.GOOS

// dockerHasOwnKernel says whether this machine's Docker can keep code nobody
// trusts apart, and if not, why. It can with gVisor's runsc on a Linux host.
// The network rules need nftables too, which only the stack can try: its
// check container runs at each start, and OpenSandbox waits for it.
func dockerHasOwnKernel(ctx context.Context, s *upState) (why string, ok bool) {
	const needs = "the gVisor setup needs Docker on a Linux host"
	if upGOOS != "linux" {
		return needs, false
	}
	info, err := dockerOutput(ctx, s, "info", "--format", "{{.OSType}} {{json .Runtimes}}")
	if err != nil {
		return "docker info failed: " + err.Error(), false
	}
	system, list, _ := strings.Cut(info, " ")
	if system != "linux" {
		return needs, false
	}
	var runtimes map[string]any
	if err := json.Unmarshal([]byte(list), &runtimes); err != nil {
		return "docker info lists no runtimes: " + err.Error(), false
	}
	if _, ok := runtimes["runsc"]; !ok {
		return "Docker here has no runtime named runsc, which is gVisor. To install it, follow step 1 at " + upGVisorGuide + ". It needs root once and restarts Docker. Then run up again", false
	}
	return "", true
}

// planGVisor says why the stack for code nobody trusts cannot be made here.
// It changes nothing.
func planGVisor(ctx context.Context, s *upState, again string) error {
	const freestyle = "differently up --provider freestyle --code untrusted"
	refuse := func(why string, next ...string) error {
		return upFail("not-isolated", "on this machine a sandbox would be a plain container, which shares the machine's kernel. That is not a boundary for code you do not trust, so up does not set it up. "+why+
			". Other ways: a Freestyle microVM, if the code may run there, or microVMs on a machine of yours with KVM (https://different-ai.github.io/differently/docs/guides/opensandbox-pools/)", next...)
	}
	// Before Docker is asked for: starting it would not help there.
	if upGOOS != "linux" {
		why, _ := dockerHasOwnKernel(ctx, s)
		return refuse(why, freestyle)
	}
	if err := checkDocker(ctx, s, again); err != nil {
		return err
	}
	if why, ok := dockerHasOwnKernel(ctx, s); !ok {
		return refuse(why, again, freestyle)
	}
	if image, version := upServerImage(); !serverKnowsGVisor(version) {
		return upFail("server-too-old", fmt.Sprintf("the stack would run %s:%s, and gVisor needs a server newer than %s. Update this CLI to a newer release, which starts the server of that release, or build the server from a checkout and name it with DIFFERENTLY_IMAGE and DIFFERENTLY_VERSION: %s", image, version, upLastServerWithoutGVisor, upGVisorGuide), again)
	}
	names, err := dockerOutput(ctx, s, "network", "ls", "--quiet", "--filter", "name=^"+upSandboxNetwork+"$")
	if err != nil {
		return err
	}
	if names != "" {
		return otherGVisorStack()
	}
	return nil
}

func otherGVisorStack() error {
	return upFail("stack-exists", fmt.Sprintf("this Docker already has the network %s, which belongs to another gVisor stack, and a machine can have one. Use that stack, or remove it with docker compose down in its folder. If nothing uses the network, delete it with: docker network rm %s", upSandboxNetwork, upSandboxNetwork))
}

var composeServerVersion = regexp.MustCompile(`\$\{DIFFERENTLY_VERSION:-([^}]+)\}`)

// upServerImage is the server image a new stack runs, as writeDockerSetup
// sets it: the Compose file's, or the one the environment names.
func upServerImage() (image, version string) {
	image = "ghcr.io/different-ai/differently-server"
	if m := composeServerVersion.FindSubmatch(compose.File); m != nil {
		version = string(m[1])
	}
	if named := os.Getenv("DIFFERENTLY_IMAGE"); named != "" {
		image = named
		if v := os.Getenv("DIFFERENTLY_VERSION"); v != "" {
			version = strings.TrimPrefix(v, "v")
		}
	}
	return image, version
}

// serverKnowsGVisor compares an image tag. One that is no version, such as
// that of a person's own build, is let through: a server that does not know
// the setting refuses to start with it, and gvisorStartFailure says so.
func serverKnowsGVisor(tag string) bool {
	return !semver.IsValid("v"+tag) || semver.Compare("v"+tag, "v"+upLastServerWithoutGVisor) > 0
}

// isolationKept refuses a stack whose .env asks for other sandboxes than the
// ones up made it for. A sandbox keeps the runtime it was created with, so a
// switch would leave plain containers behind, or put code nobody trusts in
// new ones.
func (d upDir) isolationKept(s *upState) error {
	if s.Setup != upDocker {
		return nil
	}
	profiles := d.env("COMPOSE_PROFILES")
	was := "COMPOSE_PROFILES=" + upGVisor
	if s.gvisor() {
		if slices.Contains(strings.Split(profiles, ","), upGVisor) {
			return nil
		}
	} else {
		if profiles == "" {
			return nil
		}
		was = "no COMPOSE_PROFILES"
	}
	return upFail("isolation-changed", fmt.Sprintf("%s has COMPOSE_PROFILES=%s, and up made this setup with %s. Sandboxes keep the runtime they were created with, so up does not switch. Put it back, or delete the setup and start over", d.path(upEnvFile), profiles, was),
		"differently up stop --delete-data")
}

// upDockerEnv is this process's environment without what would change which
// stack or which Docker a command is about: the stack's settings are in its
// .env, and an exported variable would win over them.
func upDockerEnv(s *upState) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(name, "COMPOSE_"), strings.HasPrefix(name, "DIFFERENTLY_"), strings.HasPrefix(name, "SANDBOX_"),
			name == "OPENSANDBOX_API_KEY", name == "DOCKER_HOST", name == "DOCKER_CONTEXT":
			continue
		}
		env = append(env, kv)
	}
	if s.DockerHost != "" {
		return append(env, "DOCKER_HOST="+s.DockerHost)
	}
	return append(env, "DOCKER_CONTEXT="+s.DockerContext)
}

func dockerOutput(ctx context.Context, s *upState, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = upDockerEnv(s)
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			err = fmt.Errorf("%s", firstLine(msg))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// upCompose runs docker compose on the setup's stack.
func upCompose(ctx context.Context, d upDir, s *upState, progress io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "docker", append([]string{"compose", "--project-name", upComposeProject}, args...)...)
	cmd.Dir, cmd.Env = string(d), upDockerEnv(s)
	cmd.Stdout, cmd.Stderr = progress, progress
	return cmd.Run()
}

// upServiceLog is the end of what one of the stack's services printed.
func upServiceLog(ctx context.Context, d upDir, s *upState, service string) string {
	var out bytes.Buffer
	if upCompose(ctx, d, s, &out, "logs", "--no-color", "--no-log-prefix", "--tail", "20", service) != nil {
		return ""
	}
	return strings.TrimSpace(out.String())
}

// checkDocker fills in which Docker this machine uses, and says why the
// stack cannot start there. It changes nothing.
func checkDocker(ctx context.Context, s *upState, again string) error {
	if _, err := exec.LookPath("docker"); err != nil {
		return upFail("no-docker", "Docker is not installed. Install Docker Engine 25 or newer with the Compose plugin (https://docs.docker.com/engine/install/), then run up again", again)
	}
	if s.DockerHost = os.Getenv("DOCKER_HOST"); s.DockerHost == "" {
		if s.DockerContext = os.Getenv("DOCKER_CONTEXT"); s.DockerContext == "" {
			name, err := exec.CommandContext(ctx, "docker", "context", "show").Output()
			if err != nil {
				return upFail("docker-not-working", "docker context show failed: "+err.Error(), again)
			}
			s.DockerContext = strings.TrimSpace(string(name))
		}
	}
	endpoint := s.DockerHost
	if endpoint == "" {
		var err error
		if endpoint, err = dockerOutput(ctx, s, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}", s.DockerContext); err != nil {
			return upFail("docker-not-working", "docker context inspect failed: "+err.Error(), again)
		}
	}
	if !strings.HasPrefix(endpoint, "unix:") && !strings.HasPrefix(endpoint, "npipe:") {
		return upFail("docker-elsewhere", "the docker command here controls another machine ("+endpoint+"). Run up on that machine, or choose a local Docker with DOCKER_CONTEXT", again)
	}
	engine, err := dockerOutput(ctx, s, "version", "--format", "{{.Server.Version}}")
	if err != nil {
		return upFail("docker-not-running", "Docker does not answer: "+err.Error()+". Start it, then run up again", again)
	}
	if !versionAtLeast(engine, 25) {
		return upFail("docker-too-old", "Docker Engine is "+engine+", and the stack needs 25 or newer", again)
	}
	plugin, err := dockerOutput(ctx, s, "compose", "version", "--short")
	if err != nil {
		return upFail("no-docker-compose", "the Docker Compose plugin is not installed (https://docs.docker.com/compose/install/)", again)
	}
	if !versionAtLeast(plugin, 2, 23, 1) {
		return upFail("docker-too-old", "Docker Compose is "+plugin+", and the stack needs 2.23.1 or newer", again)
	}
	return nil
}

// checkNoOtherStack refuses a Docker that already has the stack, made by
// hand or by another person's up: starting a second would mix their
// sandboxes, and starting over it would replace its containers.
func checkNoOtherStack(ctx context.Context, s *upState) error {
	rows, err := dockerOutput(ctx, s, "ps", "-a", "--filter", "label=com.docker.compose.service=opensandbox-server",
		"--format", `{{.Label "com.docker.compose.project"}} {{.Label "com.docker.compose.project.working_dir"}}`)
	if err != nil {
		return err
	}
	for row := range strings.Lines(rows) {
		project, dir, _ := strings.Cut(strings.TrimSpace(row), " ")
		if project == "differently" || project == upComposeProject {
			return upFail("stack-exists", fmt.Sprintf("this Docker already runs a Differently stack (Compose project %s, from %s). up leaves it as it is. To use it: %s#use-it-from-your-machine", project, dir, upDockerGuide))
		}
	}
	volume := upComposeProject + "_differently-data"
	names, err := dockerOutput(ctx, s, "volume", "ls", "--quiet", "--filter", "name="+volume)
	if err != nil {
		return err
	}
	if names != "" {
		return upFail("records-exist", fmt.Sprintf("the Docker volume %s holds the records of an earlier setup whose folder is gone. up leaves it as it is. If you do not need those records, delete them with: docker volume rm %s", volume, volume))
	}
	return nil
}

// writeDockerSetup makes the stack's two files, keeping any that an
// interrupted run already made.
func writeDockerSetup(ctx context.Context, d upDir, s *upState, port string) error {
	_, operator, _ := auth.NewToken()
	_, runtime, _ := auth.NewToken()
	env := []string{
		"COMPOSE_PROJECT_NAME=" + upComposeProject,
		"DIFFERENTLY_BOOTSTRAP_TOKEN=" + operator,
		"DIFFERENTLY_SECRETS_KEY=" + secrets.NewKey(),
		"OPENSANDBOX_API_KEY=" + runtime,
		"DIFFERENTLY_PORT=" + port,
	}
	if s.gvisor() {
		env = append(env, "COMPOSE_PROFILES="+upGVisor)
	}
	// A mirror, or an image built from a checkout. The install script reads
	// DIFFERENTLY_VERSION too, written with a v that no image tag has.
	if image := os.Getenv("DIFFERENTLY_IMAGE"); image != "" {
		env = append(env, "DIFFERENTLY_IMAGE="+image)
		if v := os.Getenv("DIFFERENTLY_VERSION"); v != "" {
			env = append(env, "DIFFERENTLY_VERSION="+strings.TrimPrefix(v, "v"))
		}
	}
	// Sandbox ports are published on the default bridge's address, which is
	// 172.17.0.1 unless this Docker was set up otherwise.
	if gw, err := dockerOutput(ctx, s, "network", "inspect", "bridge", "--format", "{{(index .IPAM.Config 0).Gateway}}"); err == nil && net.ParseIP(gw) != nil && gw != "172.17.0.1" {
		env = append(env, "SANDBOX_BRIDGE_GATEWAY="+gw)
	}
	if err := d.writeOnce(upEnvFile, []byte(strings.Join(env, "\n")+"\n")); err != nil {
		return err
	}
	return d.writeOnce(upComposeFile, compose.File)
}

func startUpDocker(ctx context.Context, d upDir, s *upState, progress io.Writer) error {
	var said bytes.Buffer
	if err := upCompose(ctx, d, s, io.MultiWriter(progress, &said), "up", "--detach", "--wait", "--wait-timeout", "300"); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.gvisor() {
			if why := gvisorStartFailure(ctx, d, s, said.String()); why != nil {
				return why
			}
		}
		return upFail("stack-not-started", fmt.Sprintf("docker compose could not start the stack (%v). Its own words are above. See its logs with: docker compose --project-directory %s logs, and the causes at %s#if-something-fails", err, shellWord(string(d)), upDockerGuide), "differently up")
	}
	s.LiveAtStop, s.StoppedAt = nil, nil
	return d.save(s)
}

// gvisorStartFailure says what a stack for code nobody trusts lacked, from
// what Compose and the stack's own checks said; nil when it was something
// else. OpenSandbox does not start then, so no sandbox can be made.
func gvisorStartFailure(ctx context.Context, d upDir, s *upState, said string) error {
	const again, safe = "differently up", ". The stack makes no sandbox until this works"
	// nft ends with a copy of the rule and a line of ^ under it.
	last := func(log string) string {
		lines := strings.Split(log, "\n")
		for _, line := range slices.Backward(lines) {
			if strings.Contains(line, "rror") {
				return line
			}
		}
		return lines[len(lines)-1]
	}
	switch {
	case strings.Contains(said, "invalid runtime name"):
		return upFail("gvisor-missing", "Docker no longer has the runtime runsc, which is gVisor. Install it as in step 1 at "+upGVisorGuide+", restart Docker, then run up again", again)
	case strings.Contains(said, "same bridge name"), strings.Contains(said, upSandboxNetwork+" was found but"):
		return otherGVisorStack()
	}
	if log := upServiceLog(ctx, d, s, "sandbox-firewall"); log != "" && !strings.Contains(log, "network rules are in place") {
		return upFail("network-not-blocked", "the container that blocks the sandboxes' network could not put its rules in place: "+last(log)+". It needs nftables in this machine's kernel"+safe, again)
	}
	if log := upServiceLog(ctx, d, s, "sandbox-check"); log != "" && !strings.HasPrefix(last(log), "under gVisor") {
		return upFail("sandbox-check-failed", "the stack runs a check as a sandbox would before it allows any, and it failed: "+last(log)+". A firewall on this machine, or a runsc that is not gVisor's, can be the cause: "+upDockerGuide+"#if-something-fails"+safe, again)
	}
	if strings.Contains(upServiceLog(ctx, d, s, "server"), "config.isolation must be") {
		return upFail("server-too-old", "the server image does not know gVisor. It needs one newer than "+upLastServerWithoutGVisor+". Name it with DIFFERENTLY_IMAGE and DIFFERENTLY_VERSION in "+d.path(upEnvFile)+", then run up again", again)
	}
	return nil
}

// versionAtLeast compares the leading numbers of a version such as
// "v2.40.3-desktop.1". One it cannot read is let through: Docker's own error
// is better than a wrong refusal.
func versionAtLeast(v string, want ...int) bool {
	parts := strings.FieldsFunc(strings.TrimPrefix(v, "v"), func(r rune) bool { return r < '0' || r > '9' })
	for i, w := range want {
		if i >= len(parts) {
			return i == 0
		}
		n, err := strconv.Atoi(parts[i])
		if err != nil || n > w {
			return true
		}
		if n < w {
			return false
		}
	}
	return true
}
