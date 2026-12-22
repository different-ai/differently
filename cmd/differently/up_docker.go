package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/different-ai/differently/deploy/compose"
	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/secrets"
)

// The Docker setup: the stack of docs/deploy/docker.md, from the Compose
// file built into the CLI, on this machine's Docker.

// upComposeProject keeps the stack apart from one started by hand from the
// guide, whose project is named differently.
const upComposeProject = "differently-up"

const upDockerGuide = "https://different-ai.github.io/differently/docs/deploy/docker/"

// upDockerIsolation is what a sandbox gets on this machine's Docker.
const upDockerIsolation = "a plain container that shares this machine's kernel. Code in one sandbox can run commands in another, whatever its project, and can reach this machine's own services. Use it for one team and code you trust"

// dockerHasOwnKernel says whether this machine's Docker can keep code nobody
// trusts apart. The stack runs plain containers only, so it cannot. This is
// the place for a runtime that can, such as gVisor: detect it here, and have
// writeDockerSetup turn it on in .env.
func dockerHasOwnKernel() bool { return false }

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

// checkDocker fills in which Docker this machine uses, and says why the
// stack cannot start there. It changes nothing.
func checkDocker(ctx context.Context, s *upState) error {
	again := "differently up --where here --code trusted"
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
	if err := upCompose(ctx, d, s, progress, "up", "--detach", "--wait", "--wait-timeout", "300"); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return upFail("stack-not-started", fmt.Sprintf("docker compose could not start the stack (%v). Its own words are above. See its logs with: docker compose --project-directory %s logs, and the causes at %s#if-something-fails", err, shellWord(string(d)), upDockerGuide), "differently up")
	}
	s.LiveAtStop, s.StoppedAt = nil, nil
	return d.save(s)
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
