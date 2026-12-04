package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
	"github.com/spf13/cobra"
)

type installJob struct {
	PlanID string   `json:"planId,omitempty"`
	Status string   `json:"status"`
	Steps  []string `json:"steps"`
	Error  string   `json:"error,omitempty"`
}

type deployedProvider struct {
	Name    string `json:"name"`
	Host    string `json:"host"`
	Runtime string `json:"runtime"`
	Storage string `json:"storage"`
}

func providerReceipt(plan installPlan) *deployedProvider {
	return &deployedProvider{plan.Request.Name, plan.Request.Cloud, plan.Runtime, plan.Storage}
}

type installWizardSession struct {
	ready          *installPlan
	completedPlans map[string]*completedInstall

	ctx          context.Context
	mu           sync.Mutex
	job          installJob
	fix          installJob
	openWork     openWorkJob
	management   map[string]installManagement
	connections  map[string]installConnection
	connectionMu sync.Mutex
}

type completedInstall struct {
	plan              installPlan
	installation      *installation
	openWorkNamespace string
}

func (s *installWizardSession) completed(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.completedPlans[id] != nil
}

type installManagement struct {
	URL        string
	Connection settings
}

type installAction struct {
	Request     installRequest `json:"request"`
	PlanID      string         `json:"planId"`
	ProviderKey string         `json:"providerKey,omitempty"`
}

func installReply(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
}

func decodeInstallAction(w http.ResponseWriter, r *http.Request) (installAction, error) {
	var action installAction
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&action); err != nil {
		return action, fmt.Errorf("invalid installation request")
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return action, fmt.Errorf("provide one installation request")
	}
	return action, nil
}

func reviewedInstallAction(w http.ResponseWriter, r *http.Request) (installAction, installPlan, error) {
	action, err := decodeInstallAction(w, r)
	if err != nil {
		return action, installPlan{}, err
	}
	plan, err := makeInstallPlan(action.Request)
	if err == nil && action.PlanID != plan.ID {
		err = fmt.Errorf("the installation plan changed. Review it again before continuing")
	}
	return action, plan, err
}

// startCloudLogin opens a cloud CLI's browser sign-in and returns once it has
// started. Practice mode replaces it.
var startCloudLogin = func(ctx context.Context, tool string, args []string) error {
	login, cancel := context.WithTimeout(ctx, 6*time.Minute)
	command := exec.CommandContext(login, tool, args...)
	command.Env = append(os.Environ(), "AZURE_CORE_LOGIN_EXPERIENCE_V2=off")
	if err := command.Start(); err != nil {
		cancel()
		return err
	}
	go func() { defer cancel(); _ = command.Wait() }()
	return nil
}

func (a *localConsole) installRoutes(mux *http.ServeMux) {
	state := a.install
	if state == nil {
		ctx := a.run
		if ctx == nil {
			ctx = context.Background()
		}
		state = &installWizardSession{ctx: ctx, management: map[string]installManagement{}}
		a.install = state
	}
	mux.HandleFunc("GET /local/install/deployment", func(w http.ResponseWriter, r *http.Request) {
		var current *deployedProvider
		if a.parentSession != nil && a.parentSession.completed(a.managedPlan.ID) {
			current = providerReceipt(a.managedPlan)
		}
		state.mu.Lock()
		defer state.mu.Unlock()
		var latest *deployedProvider
		if state.ready != nil {
			latest = providerReceipt(*state.ready)
		}
		writeLocalJSON(w, map[string]any{"current": current, "latest": latest})
	})
	mux.HandleFunc("POST /local/install/open-deployment", func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		plan := state.ready
		state.mu.Unlock()
		if plan == nil {
			installReply(w, 409, fmt.Errorf("no successful deployment in this setup session"))
			return
		}
		m, err := state.manage(r.Context(), *plan, a)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		writeLocalJSON(w, map[string]string{"url": m.URL})
	})
	state.openWorkRoutes(mux)
	state.fixRoutes(mux)
	mux.HandleFunc("GET /local/install/status", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		writeLocalJSON(w, installCloudDiscovery(r.Context(), a.connection(), installCloudSelection{
			Platform: query.Get("cloud"), Account: query.Get("account"), Identity: query.Get("identity"),
		}))
	})
	mux.HandleFunc("GET /local/install/cloudflare-zones", func(w http.ResponseWriter, r *http.Request) {
		zones, err := installCloudflareZones(r.Context(), r.URL.Query().Get("account"))
		if err != nil {
			installReply(w, http.StatusBadRequest, err)
			return
		}
		writeLocalJSON(w, zones)
	})
	mux.HandleFunc("POST /local/install/review", func(w http.ResponseWriter, r *http.Request) {
		action, err := decodeInstallAction(w, r)
		if err != nil {
			installReply(w, 400, err)
			return
		}
		plan, err := makeInstallPlan(action.Request)
		if err != nil {
			installReply(w, 422, err)
			return
		}
		writeLocalJSON(w, plan)
	})
	mux.HandleFunc("POST /local/install/export", func(w http.ResponseWriter, r *http.Request) {
		_, plan, err := reviewedInstallAction(w, r)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+plan.Request.Name+`-install.zip"`)
		_ = writeInstallExport(w, plan)
	})
	mux.HandleFunc("POST /local/install/login/{cloud}", func(w http.ResponseWriter, r *http.Request) {
		tool, args := "gcloud", []string{"auth", "login", "--force", "--quiet"}
		switch r.PathValue("cloud") {
		case "azure":
			tool, args = "az", []string{"login", "--output", "none"}
		case "cloudflare":
			tool, args = "wrangler", []string{"login"}
		case "gcp":
		default:
			installReply(w, 404, fmt.Errorf("choose Azure or Google Cloud"))
			return
		}
		if err := startCloudLogin(state.ctx, tool, args); err != nil {
			installReply(w, 409, fmt.Errorf("could not open %s sign-in: %w", tool, err))
			return
		}
		writeLocalJSON(w, map[string]bool{"started": true})
	})
	mux.HandleFunc("GET /local/install/job", func(w http.ResponseWriter, _ *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()
		writeLocalJSON(w, state.job)
	})
	mux.HandleFunc("POST /local/install/deploy", func(w http.ResponseWriter, r *http.Request) {
		action, plan, err := reviewedInstallAction(w, r)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		if practiceRun != nil {
			installReply(w, 409, errors.New("practice mode does not simulate connecting a provider as a pool. The practice server already has simulated capacity: create a sandbox from a project"))
			return
		}
		state.mu.Lock()
		if state.job.Status == "running" {
			state.mu.Unlock()
			installReply(w, 409, fmt.Errorf("an installation is running"))
			return
		}
		inst := a.currentInstallation()
		state.job = installJob{PlanID: plan.ID, Status: "running", Steps: []string{"Started reviewed plan"}}
		state.mu.Unlock()
		go func() {
			ctx, cancel := context.WithTimeout(state.ctx, 12*time.Minute)
			defer cancel()
			err := deployInstall(ctx, plan, action.ProviderKey, a.connection(), func(step string) {
				state.mu.Lock()
				defer state.mu.Unlock()
				state.job.Steps = append(state.job.Steps, step)
			})
			state.mu.Lock()
			defer state.mu.Unlock()
			state.job.Status = "ready"
			if err != nil {
				state.job.Status, state.job.Error = "failed", err.Error()
			} else {
				if state.completedPlans == nil {
					state.completedPlans = make(map[string]*completedInstall)
				}
				state.completedPlans[plan.ID] = &completedInstall{plan: plan, installation: inst}
				state.ready = &plan
			}
		}()
		writeLocalJSON(w, map[string]bool{"started": true})
	})
	mux.HandleFunc("POST /local/install/manage", func(w http.ResponseWriter, r *http.Request) {
		_, plan, err := reviewedInstallAction(w, r)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		management, err := state.manage(r.Context(), plan, a)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		writeLocalJSON(w, map[string]string{"url": management.URL})
	})
	mux.HandleFunc("POST /local/install/connection", func(w http.ResponseWriter, r *http.Request) {
		_, plan, err := reviewedInstallAction(w, r)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		state.mu.Lock()
		ready := state.job.Status == "ready" && state.job.PlanID == plan.ID
		state.mu.Unlock()
		if !ready {
			installReply(w, 409, fmt.Errorf("deploy the reviewed plan before requesting its connection"))
			return
		}
		state.connectionMu.Lock()
		defer state.connectionMu.Unlock()
		if saved, ok := state.connections[plan.ID]; ok {
			writeLocalJSON(w, saved)
			return
		}
		management, err := state.manage(r.Context(), plan, a)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		handoff, err := connectionHandoff(r.Context(), plan, management.Connection)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		if state.connections == nil {
			state.connections = make(map[string]installConnection)
		}
		state.connections[plan.ID] = handoff
		writeLocalJSON(w, handoff)
	})
	mux.HandleFunc("POST /local/install/test", func(w http.ResponseWriter, r *http.Request) {
		_, plan, err := reviewedInstallAction(w, r)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		management, err := state.manage(r.Context(), plan, a)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		run, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		sandbox, err := smokeInstall(run, management.Connection, plan)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		writeLocalJSON(w, sandbox)
	})
}

func (s *installWizardSession) manage(ctx context.Context, plan installPlan, parent *localConsole) (installManagement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.management[plan.ID]; ok {
		return existing, nil
	}
	connection := parent.connection()
	if plan.Request.Cloud != "existing" {
		var err error
		connection, err = forwardInstalled(ctx, s.ctx, plan.Request)
		if err != nil {
			return installManagement{}, err
		}
	}
	if status := readDeployment(ctx, connection); !status.Authenticated {
		return installManagement{}, fmt.Errorf("the selected Differently control plane is not ready or its operator key is unavailable")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return installManagement{}, err
	}
	child, err := newLocalConsole(connection, listener.Addr())
	if err != nil {
		_ = listener.Close()
		return installManagement{}, err
	}
	child.setupFile = parent.setupFile
	child.parentSession, child.managedPlan = s, plan
	if done := s.completedPlans[plan.ID]; done != nil {
		if done.installation != nil {
			child.setInstallation(*done.installation)
		}
	} else if inst := parent.currentInstallation(); inst != nil {
		child.setInstallation(*inst)
	}
	go func() { _ = serveLocalConsole(s.ctx, listener, child) }()
	result := installManagement{URL: child.address("/"), Connection: connection}
	s.management[plan.ID] = result
	return result, nil
}

func forwardInstalled(ctx, owner context.Context, p installRequest) (settings, error) {
	if practiceRun != nil {
		return settings{}, errPracticeOnly
	}
	host := installCloudHost(ctx, p.Cloud, p.cloudSelection())
	if !host.matches(p) || !slices.ContainsFunc(host.Targets, func(t installTarget) bool {
		return t.Context == p.Context && t.Region == p.Region
	}) {
		return settings{}, fmt.Errorf("the reviewed cloud account is unavailable")
	}
	raw, err := installExec(ctx, "read deployment operator credential", nil, "kubectl", "--context", p.Context, "-n", p.Name,
		"get", "secret", p.Name+"-operator", "-o", `jsonpath={.data.bootstrap-token}`)
	if err != nil {
		return settings{}, err
	}
	token, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(token) == 0 {
		return settings{}, fmt.Errorf("deployment operator credential is missing")
	}
	forward, cancel := context.WithCancel(owner)
	command := exec.CommandContext(forward, "kubectl", "--context", p.Context, "-n", p.Name,
		"port-forward", "--address", "127.0.0.1", "service/"+p.Name+"-server", ":8080")
	output, err := command.StdoutPipe()
	if err != nil {
		cancel()
		return settings{}, err
	}
	if err := command.Start(); err != nil {
		cancel()
		return settings{}, err
	}
	address := make(chan string, 1)
	go func() {
		defer cancel()
		scanner := bufio.NewScanner(output)
		sent := false
		for scanner.Scan() {
			if !sent && strings.HasPrefix(scanner.Text(), "Forwarding from 127.0.0.1:") {
				fields := strings.Fields(scanner.Text())
				if len(fields) > 2 {
					_, port, _ := net.SplitHostPort(fields[2])
					if n, _ := strconv.Atoi(port); n > 0 {
						address <- "http://" + fields[2]
						sent = true
					}
				}
			}
		}
		_ = command.Wait()
		if !sent {
			address <- ""
		}
	}()
	select {
	case <-ctx.Done():
		cancel()
		return settings{}, ctx.Err()
	case <-time.After(20 * time.Second):
		cancel()
		return settings{}, fmt.Errorf("the Kubernetes API forward did not become ready")
	case url := <-address:
		if url == "" {
			cancel()
			return settings{}, fmt.Errorf("cannot open the Differently Kubernetes service")
		}
		return settings{URL: url, APIKey: string(token)}, nil
	}
}

func smokeInstall(ctx context.Context, connection settings, plan installPlan) (api.Sandbox, error) {
	operator := client.New(connection.URL, connection.APIKey)
	p := plan.Request
	if p.Cloud == "existing" && p.ExistingMode == "connect" {
		return api.Sandbox{}, fmt.Errorf("connect-only leaves placement unchanged. Select a placement mode before requesting a provider smoke test")
	}
	const smokeOrg = "differently-install-check"
	var orgs api.List[api.Organization]
	if err := operator.Do(ctx, "GET", "/v1/admin/organizations", nil, &orgs); err != nil {
		return api.Sandbox{}, err
	}
	var org api.Organization
	for _, item := range orgs.Items {
		if item.Name == smokeOrg {
			org = item
			break
		}
	}
	if org.ID == "" {
		var result struct {
			Organization api.Organization `json:"organization"`
		}
		if err := operator.Do(ctx, "POST", "/v1/admin/organizations", map[string]string{"name": smokeOrg}, &result); err != nil {
			return api.Sandbox{}, err
		}
		org = result.Organization
	}
	var project api.Project
	name := "smoke-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := operator.Do(ctx, "POST", "/v1/projects", map[string]string{"orgId": org.ID, "name": name}, &project); err != nil {
		return api.Sandbox{}, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = operator.Do(cleanup, "DELETE", "/v1/projects/"+project.ID, nil, nil)
	}()
	sb, err := operator.CreateSandbox(ctx, api.CreateSandboxRequest{ProjectID: project.ID, TTLSeconds: 180,
		Classification: "public", Capabilities: []string{"exec"}, Placement: &api.Placement{AllowedPools: []string{p.Execution}}}, false)
	if err != nil {
		return sb, err
	}
	running, runErr := operator.WaitSandbox(ctx, sb.ID, api.StatusRunning, 2*time.Minute)
	if runErr == nil {
		var exec api.ExecResult
		runErr = operator.Do(ctx, "POST", "/v1/sandboxes/"+sb.ID+"/exec", api.ExecRequest{Args: []string{"printf", "%s", "differently-ready"}}, &exec)
		if runErr == nil && (exec.ExitCode != 0 || exec.Stdout != "differently-ready") {
			runErr = fmt.Errorf("the test sandbox returned unexpected output")
		}
	}
	cleanup, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := operator.DeleteSandbox(cleanup, sb.ID); err != nil {
		return sb, fmt.Errorf("test sandbox %s cleanup: %w", sb.ID, err)
	}
	if _, err := operator.WaitSandbox(cleanup, sb.ID, api.StatusTerminated, 80*time.Second); err != nil {
		return sb, fmt.Errorf("test sandbox %s termination: %w", sb.ID, err)
	}
	return running, runErr
}

func serveInstallWizard(cmd *cobra.Command, noOpen bool) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	admin, err := newLocalConsole(load(), listener.Addr())
	if err != nil {
		_ = listener.Close()
		return err
	}
	if inst, err := resolveInstallation(); err == nil {
		if _, err := os.Stat(inst.File); err == nil {
			admin.setInstallation(inst)
		}
	}
	admin.install = &installWizardSession{ctx: ctx, management: map[string]installManagement{}}
	address := admin.address("/providers/setup")
	fmt.Fprintln(cmd.OutOrStdout(), address)
	if !noOpen {
		_ = openBrowser(address)
	}
	return serveLocalConsole(ctx, listener, admin)
}
