package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/different-ai/differently/internal/prereq"
)

// The local console's side of the prerequisites: what is installed, and the
// offer to install what is not. The rules are the ones the install wizard's
// setup steps follow:
//
//   - The page sends a program and a method's ID, never a command. The
//     command is the one this file's table has for this machine, looked up
//     again when the request arrives.
//   - Nothing runs until the person presses the button under the command
//     the page showed.
//   - A method that asks for a password is shown to copy and never run:
//     the local console has no terminal to ask in.
//   - One install at a time, and the version is checked again afterwards.

// toolJobs is the one install the local console may be running.
type toolJobs struct {
	mu  sync.Mutex
	job installJob
}

// toolInstallTimeout bounds an install the page started.
const toolInstallTimeout = 20 * time.Minute

// toolPage is what GET /local/tools answers.
type toolPage struct {
	toolReport
	Job installJob `json:"job"`
}

func decodeOne(w http.ResponseWriter, r *http.Request, v any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return fmt.Errorf("invalid request")
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("provide one request")
	}
	return nil
}

// stepWriter turns a program's output into a job's steps, a line each, and
// keeps the last of them.
type stepWriter struct {
	jobs *toolJobs
	rest string
}

const toolJobLines = 200

func (s *stepWriter) Write(p []byte) (int, error) {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	s.rest += string(p)
	for {
		line, rest, ok := strings.Cut(s.rest, "\n")
		if !ok {
			break
		}
		s.rest = rest
		// Progress bars redraw a line with carriage returns: keep the last.
		if i := strings.LastIndex(strings.TrimRight(line, "\r"), "\r"); i >= 0 {
			line = line[i+1:]
		}
		if line = strings.TrimSpace(line); line != "" {
			s.jobs.job.Steps = append(s.jobs.job.Steps, line)
		}
	}
	if n := len(s.jobs.job.Steps); n > toolJobLines {
		s.jobs.job.Steps = append(s.jobs.job.Steps[:1], s.jobs.job.Steps[n-toolJobLines+1:]...)
	}
	return len(p), nil
}

func (a *localConsole) toolRoutes(mux *http.ServeMux) {
	jobs := &a.tools
	mux.HandleFunc("GET /local/tools", func(w http.ResponseWriter, r *http.Request) {
		page := toolPage{toolReport: toolsReport(r.Context())}
		jobs.mu.Lock()
		page.Job = jobs.job
		jobs.mu.Unlock()
		writeLocalJSON(w, page)
	})
	mux.HandleFunc("GET /local/tools/job", func(w http.ResponseWriter, _ *http.Request) {
		jobs.mu.Lock()
		defer jobs.mu.Unlock()
		writeLocalJSON(w, jobs.job)
	})
	mux.HandleFunc("POST /local/tools/use", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Program string `json:"program"`
		}
		if err := decodeOne(w, r, &req); err != nil {
			installReply(w, 400, err)
			return
		}
		if err := rememberTerraformTool(req.Program); err != nil {
			installReply(w, 400, err)
			return
		}
		writeLocalJSON(w, toolsReport(r.Context()))
	})
	mux.HandleFunc("POST /local/tools/install", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Program string `json:"program"`
			Method  string `json:"method"`
		}
		if err := decodeOne(w, r, &req); err != nil {
			installReply(w, 400, err)
			return
		}
		// The program that is looked up and run is one of these constants,
		// never the request's own text.
		program := ""
		switch req.Program {
		case "tofu":
			program = "tofu"
		case "terraform":
			program = "terraform"
		case "helm":
			program = "helm"
		default:
			installReply(w, 400, fmt.Errorf("install tofu, terraform or helm"))
			return
		}
		// The method is looked up again here, on this machine, so what runs
		// is this file's command and nothing the page sent.
		method, ok := prereq.FindMethod(program, req.Method, toolMachine())
		switch {
		case !ok:
			installReply(w, 409, fmt.Errorf("that way of installing %s is not available on this machine. Look again", prereq.Product(program)))
			return
		case !method.Runnable():
			installReply(w, 409, fmt.Errorf("there is no command to run for %s here. Follow %s", prereq.Product(program), method.Docs))
			return
		case method.Sudo:
			installReply(w, 409, fmt.Errorf("this command asks for your password, which the local console cannot do. Run it in a terminal, or run `differently tools install %s`", program))
			return
		}
		jobs.mu.Lock()
		if jobs.job.Status == "running" {
			jobs.mu.Unlock()
			installReply(w, 409, fmt.Errorf("an install is running"))
			return
		}
		jobs.job = installJob{PlanID: program, Status: "running", Steps: []string{"Started: install " + prereq.Product(program) + " with " + method.Label}}
		jobs.mu.Unlock()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), toolInstallTimeout)
			defer cancel()
			out := &stepWriter{jobs: jobs}
			err := toolInstaller(ctx, method, nil, out)
			var status prereq.Status
			if err == nil {
				status = prereq.Check(ctx, toolRunner, program)
				switch {
				case status.OK && program != "helm":
					err = rememberTerraformTool(program)
				case status.OK:
				case status.Found:
					err = fmt.Errorf("the install ran, and `%s` on the PATH is still %s (%s)", program, status.Version, status.Path)
				default:
					err = fmt.Errorf("the install ran, and `%s` is not on the PATH the local console started with. Start `differently console` again from a new terminal", program)
				}
			}
			jobs.mu.Lock()
			defer jobs.mu.Unlock()
			if err != nil {
				jobs.job.Status, jobs.job.Error = "failed", err.Error()
				return
			}
			jobs.job.Status = "ready"
			jobs.job.Steps = append(jobs.job.Steps, fmt.Sprintf("%s is installed (%s)", status, status.Path))
		}()
		writeLocalJSON(w, map[string]any{"started": true, "command": method.Lines})
	})
}
